#!/usr/bin/env bash
# cluster.sh: the Dispatch load test on a full-size copy of Dispatch, its Postgres, two Envoy
# listeners and a three-pod NATS JetStream hub in a Kubernetes namespace, driven from a Legion
# worker pod (INFRA-598). It installs the copy from manifests/, seeds it, runs loadgen steps from a
# runner pod inside it, samples every copy container's cgroup, collects, and removes the copy.
#
#   cluster.sh -h | --help | help
#   cluster.sh <subcommand> -h | --help
#
#   cluster.sh up --namespace NS --storage-class SC --dispatch-commit SHA --pg-major 18
#                 --production-repo OWNER/REPO [--pg-volume 100Gi | --source-size-gib G --claim-multiple M]
#                 [--pg-log-volume 64Gi]
#                 [--pg-cpu 32] [--pg-memory 208Gi] [--pg-compute-class dispatch-scratch-db|dispatch-scratch-db-large|none]
#                 [--runner-cpu 8] [--runner-memory 16Gi] [--runner-compute-class none]
#                 [--listener-image REF] [--nats-image REF] [--nats-volume 37Gi]
#                 [--stored-order-source SHA | --stored-order-checker-commit SHA]
#                 [--browsertype-commit SHA] [--dispatch-memory 32Gi] [--attribute-spend]
#                 [--listener-cpu 2] [--listener-memory 3Gi] [--listener-compute-class none]
#                 [--dispatch-listener-cpu 500m] [--dispatch-listener-memory 1Gi]
#                 [--grace-seconds 35] [--prestop-seconds 5] [--no-migrate-job] [--migrate-deadline 4500] [--bus-allow-batched]
#                 [--unindexed-documents N]
#                 [--outbox-lane-window N] [--dispatch-env NAME=VALUE]... [--production-env NAME=VALUE]...
#                 [--dispatch-cpu 16] [--layout all [--dispatch-replicas 1]
#                  | --layout split [--api-replicas 1] [--api-cpu 16] [--api-memory GI]
#                  [--api-pools SETTING=N,...] [--worker-replicas 1] [--worker-cpu 16]
#                  [--worker-memory GI] [--worker-pools SETTING=N,...]]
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
#       --pg-volume or --pg-log-volume that is not a whole number of Gi, a --nats-volume that is not one or is below
#       20Gi (The hub's data volumes, below), a --nats-image with no sha256 digest,
#       a --pg-cpu, --pg-memory or --pg-compute-class, or one of the runner's, that is no CPU count, Gi
#       or ComputeClass name, a --listener-compute-class that is no ComputeClass name, a
#       --dispatch-cpu, --listener-cpu or --dispatch-listener-cpu that is not
#       whole cores from 1 to 99 or millicores, a --dispatch-memory, --listener-memory or
#       --dispatch-listener-memory that is not a whole number of Gi from 1 to 96, and a session id
#       that is no Kubernetes label value (The session label, below).
#       Last before it takes the lock, it reads the namespace's claims and ResourceQuotas: the
#       run's claims not in the namespace yet (data-postgres-0, the Postgres claim;
#       postgres-0-private-log, its log's; the hub's nats-js-nats-0 to -2), whose sum is above the room
#       (hard less used) of a quota that sets requests.storage or
#       <storage class>.storageclass.storage.k8s.io/requests.storage, are refused, naming each
#       claim, its size and that quota's hard, used and free; a claim already in the namespace is
#       in used and not counted again. With no such quota up says so and goes on; a namespace
#       whose claims or ResourceQuotas it cannot list is refused.
#       Refuses with exit 2 while the lock ConfigMap
#       dispatch-loadtest-lock exists. Then takes the lock, mints the copy's own token issuer
#       (Dispatch's identity at the copy's listener, below), installs the copy (Postgres at
#       production's Cloud SQL tier by default, db-custom-32-212992: --pg-cpu 32 / --pg-memory
#       208Gi, requests equal to limits, on a node of the ComputeClass --pg-compute-class, default
#       dispatch-scratch-db, whose nodeSelector Autopilot answers with its toleration; a class whose
#       name ends in -large gives the Postgres pod its machine alone, since no other pod of the
#       namespace is placed beside it; from 64 CPUs on, for example --pg-cpu 96 --pg-memory 624Gi,
#       Postgres gets the settings of the machine production moves to (pg_tier); Dispatch
#       --dispatch-cpu, default 16, / --dispatch-memory, default 32Gi, which state.json keeps as its
#       Deployment's cpu and as dispatch_memory for every later
#       render, listener --listener-cpu, default 2, / --listener-memory, default 3Gi, and
#       dispatch-listener --dispatch-listener-cpu, default 500m, / --dispatch-listener-memory, default
#       1Gi, production's sizes (run-job, below, holds them to the live ones), which state.json keeps
#       as listener_cpu, listener_memory, dispatch_listener_cpu and dispatch_listener_memory for every
#       later render (listener's GOMEMLIMIT stays production's 2560MiB at any memory), listener on a
#       node of --listener-compute-class where one is given, with no other pod of the namespace beside
#       it, which state.json keeps as listener_compute_class for every later render, the token issuer
#       50m / 64Mi, NATS 3 × 5 / 32Gi, runner
#       --runner-cpu, default 8, / --runner-memory, default 16Gi, which state.json keeps as
#       runner for every later render, on a node of --runner-compute-class where one is given), checks that the
#       dispatch-listener admits Dispatch's token and takes a send's role mark from it, copies the
#       loadgen and (with --browsertype-commit) the static browsertype of that commit for browser
#       typing (below) that it built before the lock into the runner, starts the heartbeat and
#       the sampler, whose store watch reads each hub pod's data volume from then on (The hub's
#       data volumes, below), and prints each copy container's requests and limits, the two
#       listeners' sizes, listener's ComputeClass and the size of the Postgres data volume.
#       The Postgres claim is --pg-volume (default 100Gi), or, for a run at a multiple, the copy
#       at multiple M with 30% free: ceil(G × M / 0.7) Gi, G the source's size on disk in GiB
#       (production's dispatch database, 642.6 GiB on 2026-12-18, until a restored dump's size is
#       known); state.json keeps M, and copy refuses a chosen multiple above it.
#       Postgres's own log has a claim of its own, --pg-log-volume (default 64Gi), made and deleted
#       with the pod: a window at ten times production's load writes about 100 MB of it a minute,
#       most of it statement texts beside log_temp_files' lines, and nothing empties it while the
#       pod runs.
#       As in production, dispatch-listener serves Dispatch alone and runs Dispatch's own image
#       (--dispatch-image, or --dispatch-commit's), through every redeploy, rollout and rollback;
#       listener serves sessions, webhooks and the generator, and runs --listener-image.
#       --nats-image is the hub's NATS image (default manifests/nats.yaml's), taken as given.
#       Budget 74.25 CPUs, 356.81Gi of memory and 20.5Gi of ephemeral storage for the default
#       32-vCPU Postgres copy. These are the sums of container requests in manifests/, including
#       the pprof sidecar and the reloader on each of the three NATS pods. The 10 pods count
#       Postgres, Dispatch, the two listeners, the issuer, three NATS pods, nats-box and the runner.
#       up creates 13 Services, stub-chat, stub-broker, stub-identity and storage among them.
#       replay-mix adds dispatch-pods, stub-legion and stub-embed. The 5 claims request
#       275Gi on --storage-class by default: three NATS claims at 37Gi each (--nats-volume), one
#       run's writes, Postgres at 100Gi and its own log at 64Gi.
#       Changing the Postgres claim changes only the Postgres claim. db-size 4 15Gi resizes the
#       Postgres requests to 4 CPUs and 15Gi without changing its claim or, unless
#       --pg-compute-class names another, its ComputeClass.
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
#       cgroup lines. --layout all runs --dispatch-replicas servers of every role (default 1), each
#       of --dispatch-cpu and --dispatch-memory, behind the same Services; under --layout split
#       --dispatch-cpu is the default of both --api-cpu and --worker-cpu.
#       A flag of the other layout, an unknown setting, a size that is no whole
#       number from 1 to 99999 and a setting given twice are refused by name. Once its probe (below)
#       has read the image's settings table, up --layout split stops, before any Dispatch
#       Deployment or migrate Job, naming the image, each missing name and what the run made by
#       then, unless the table lists DISPATCH_ROLES and each DISPATCH_POOL_SIZE_* the layout sets.
#       The migrate step: before it renders Dispatch, up runs the Job migrate-probe, one pod of
#       Dispatch's image running `envoy-dispatch settings` and then `envoy-dispatch migrate --help`
#       with no env (manifests/migrate-probe.yaml): migrate's usage means the image carries
#       envoy-dispatch migrate, and a refusal of migrate as an unknown subcommand means it does not;
#       any other end stops up. A split whose image lists no DISPATCH_ROLES among its settings stops
#       too, since such a server runs every role and says nothing of the setting.
#       state.json keeps the answer (migrate_step). For an image that carries it, every start of the
#       copy's Dispatch on a database (up, a step's reset, copy's step 4 and the ranking Dispatch of
#       its step 2, start --reuse-copy, redeploy, replay-prepare) first runs the Job migrate-<deployment>
#       (manifests/dispatch-migrate.yaml, production's migrate Job: the build's image, production's
#       command /usr/local/bin/envoy-dispatch migrate, backoffLimit 2, the copy's Dispatch env but
#       for the Deployment's roles and pool sizes, as the namespace's default ServiceAccount) and
#       waits for it; a Job that fails stops the command, naming its image, the class of its error,
#       its exit status, its end, the step that failed and its log, logs/migrate-<deployment>.log.
#       The command's own output may quote the source's data, so it stays in the Job's pod and ends
#       with it: the container's log and termination message, and so state.json, hold each attempt's
#       times, exit status, failed step and SQLSTATE, and its release passes' times and rows.
#       Only then does it scale the build's servers, which run
#       with DISPATCH_MIGRATE_STEP=on and readiness on /readyz, and wait for them on /readyz,
#       stopping with /readyz's answer when they are not ready within 2700 s. One line of its log
#       then gives the Job's completionTime beside each server pod's startTime. The Job stays until down.
#       --unindexed-documents N (a whole number, 0 or more; up, copy, start, tenfold, prepare, shape
#       and failover take it, and refuse any other value by name before anything is created) is how
#       many of the copy's documents no server can ever index, so that loadgen seed-finish ends its
#       waits for the block index and the reference forms at that count (its -unindexed-documents).
#       A wait that stands still names the count. state.json keeps it (unindexed_documents), so every
#       later command of the run uses it until another gives the flag; without it a copy of a seed
#       takes the seed's own number in prepare and shape, and any other copy none. Beside a seed's
#       own number only that number is taken.
#       --migrate-deadline SECONDS (60 to 86400, default 4500; up, step, series, soak, redeploy,
#       rollout, copy, replay-mix, replay-prepare, replay, open-docs, all, start and tenfold take it,
#       and refuse any other value by name before anything is created) is the activeDeadlineSeconds
#       of every migrate Job and of copy's rank Job, and the command waits for each that long and
#       300 s more; state.json keeps it (migrate_deadline_seconds), so every later command of the
#       run uses it until another gives the flag. Each Job's log is kept, and state.json's
#       migrate_jobs records its start, end, deadline and the time and rows of its release pass
#       task-run-starts-fill (from the line of the pass logged before it, or the Job's start, to
#       the pass's own line; skipped where its log holds no line of it). copy and start
#       --reuse-copy keep their Jobs as the copy's stage times (copy.migrate_jobs, the logs in
#       stage-logs/copy-migrate-<deployment>.log; a Job that an earlier holder of the run ran has
#       log_lost, since its log went with that pod). On a copy of production loadgen warm-migrate
#       runs in the runner before the Job, for at most 1800 s, and reads the rows that migrate
#       looks up into the copy's memory; the Job runs whatever its result, and state.json's
#       migrate_warms (copy.migrate_warms beside copy.migrate_jobs) gives its begin, end and
#       exit status by deployment. It does not run for a Job that replay-mix starts between its
#       replay's start and end (--rollout-at's), where its reads would take the processors of the
#       database that the replay measures; a --fleet build, started before the replay, has it.
#       A cluster.sh rollout given from another shell during a replay still does these reads.
#       replay-mix puts each Job's times and pass in its
#       step, and neither its log nor its error, which may quote the database's text.
#       For an image without it, no migrate command runs and Dispatch starts as before, migrating at
#       boot and waited for on /healthz. replay-mix probes the image of each --fleet build and of the
#       --rollback-after-ddl build for itself, and starts each so too. --no-migrate-job runs no Job
#       for an image that carries it, so its servers start on the database as it is: the negative
#       control of c-copy-migrate. Such a server waits on /readyz for the receipts of its own build in
#       release_pass_receipts, which only the build's migrate step writes and a scrub empties. So each
#       start and roll under the flag first reads that table, and stops before any of the build's
#       servers starts where the table holds no receipt of the build's commit, or where the read
#       fails. Leave the flag out then: the migrate step writes the receipts even when no migration is
#       owed. A database without the table, an older build's, stops no start here.
#       The version pass: each Dispatch server and migrate Job of a build that lists
#       DISPATCH_VERSION_PASS gets it off, as production sets it, whatever the run's mix.
#       The probe's log ends the build's `envoy-dispatch settings` with its exit (`settings: exit N`):
#       a listing that exits 0 and lists no setting, or exits otherwise than a build from before the
#       settings table refusing the subcommand as unknown, stops the command before any server or Job
#       of the build is rendered, naming the listing's end, since a build stops its migrate step on a
#       DISPATCH_* setting it does not define. Every render of a build uses the answer of that build's
#       own probe.
#       --grace-seconds (default 35) and --prestop-seconds (default 5, at most the grace) are each
#       Dispatch pod's terminationGracePeriodSeconds and preStop wait, production's by default;
#       0 and 0 are the control under which a roll loses requests.
#       Each --dispatch-env NAME=VALUE (NAME of upper-case letters, digits and '_', not first a
#       digit, each NAME once) is set on every Dispatch Deployment of the run as it is applied at 0
#       replicas (dispatch-rank and a --fleet build's among them), so no pod serves without it;
#       state.json keeps the pairs (dispatch_env) for every later start of the run.
#       A finished copy whose copy.json has file_search all takes servers with DISPATCH_FILE_SEARCH=all
#       alone. tenfold --reuse-copy, shape, failover and a run-job of these refuse such a copy by their own
#       flags, before they create anything, and start, redeploy, rollout and replay-mix by the run's
#       state.json, before they start or stop a server. copy, tenfold and prepare, which make such a
#       copy, set it on the copy's servers once the copy is multiplied, where the build lists it, and
#       refuse another value; so does tenfold --from-snapshot before it starts the snapshot's copy.
#       Each --production-env NAME=VALUE, a setting production's deployment sets (the campaign
#       gives each run at the head's build its shape's), is set as --dispatch-env is where the
#       build's `envoy-dispatch settings` (the migrate probe's, above) lists NAME, and on no pod
#       where it does not, since a build stops its migrate step on a DISPATCH_* setting it does not
#       define; a NAME both flags give is refused. state.json's production_env keeps each, NAME:
#       {value, set} and, where set is false, why (the build and the count of settings it lists),
#       which up also says; dispatch_env takes those set.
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
#   cluster.sh up ... --github-fake sample|0 --github-fake-image REF@sha256
#       The copy's GitHub is the fake (loadgen github-fake of the loadtest image REF, a Deployment
#       and Service github-fake), answering at the latency sample's delay or at once. up makes the
#       run's throwaway App key (openssl genpkey) and client id into state.json and the run's
#       Secret, and the copy's Dispatch names the fake's Service as DISPATCH_GITHUB_API_BASE with
#       that App and no DISPATCH_DEV_SIGNIN. Before the copy's Dispatch starts, copy (and start
#       --reuse-copy) write the copy's pull request heads at its multiple (loadgen pr-heads, into
#       /work/copy/seeded-heads.json) and start the fake on their repositories, which reads the
#       copy's open and merged heads from the copy's database (the fake's -pg-file), lists the open
#       ones and finds the merged ones. replay-mix then reads the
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
#   cluster.sh up ... --github-fake sample|0 --github-fake-graphql-costs FILE
#       Carries FILE unchanged in ConfigMap github-fake-graphql-costs, mounted read-only at
#       /etc/github-fake/graphql-costs.json, and starts the fake with -graphql-costs at that path.
#       FILE must be a readable, nonempty regular file of at most 1 MiB (1048576 bytes), the
#       ConfigMap data limit. The fake validates the JSON table at startup (loadgen github-fake -h).
#       state.json records its sha256 as github_fake.graphql_costs.sha256. tenfold takes this up
#       flag too; without it, the fake starts with no cost table and GraphQL budgets are unmeasured.
#   cluster.sh up ... --bus-allow-batched
#       The copy's ENVOY_NOTIFICATIONS takes JetStream fast batch publishes: each time the listener
#       has made the stream (up, and each reset of NATS after it), before Dispatch starts, up sets
#       allow_batched true on it (nats stream edit --allow-fast --force through nats-box; allow_atomic
#       stays as the listener made it) and reads it back. A stream that does not read back
#       allow_batched true stops the run before any load, naming what it read. state.json's
#       bus_allow_batched_set then records that the run's setup set it, which each replay-mix step's
#       bus-stream.json carries (allow_batched_set_by_setup) to the report's bus.stream line. Off by
#       default.
#   cluster.sh up ... --outbox-lane-window N
#       Every Dispatch pod of the run, api and worker alike under either layout, runs with
#       DISPATCH_OUTBOX_LANE_WINDOW=N: how many of one lane's topic publishes the outbox sends as one
#       JetStream fast batch, 1 sending one publish at a time, each after the one before it is
#       acknowledged. Each migrate Job carries it too, as it carries the rest of Dispatch's env. N
#       is a whole number from 1 to 1000, the range the server takes: up refuses any other N before
#       it creates anything, since the server refuses it and does not start. Without the flag no
#       pod has the setting, and the server's default, 200, applies. state.json keeps N
#       (outbox_lane_window, null without the flag), which each replay-mix step's bus-stream.json
#       carries (outbox_lane_window_set_by_setup) beside the value it reads back from each Dispatch
#       pod's spec before the window (dispatch_pods). The report's bus.stream line prints both,
#       unset for a pod that has none, so a pod that runs at the server's default shows there.
#       Every Dispatch pod of the run runs with ENVOY_MACHINE_ID set to the run's id, one value for
#       them all as production's hostname is, under which the outbox takes its NATS inbox; unset, it
#       sends no fast batch. Before any load, each replay-mix reads every Dispatch pod's /healthz and
#       counts its log's line "dispatch outbox: the stream takes no fast batch, so each lane sends one
#       publish at a time" into <step>/outbox-healthz.json; under --outbox-lane-window N it stops the
#       run, naming what it read, unless each pod answers 200 with ok true, outbox_inbox "confirmed"
#       and outbox_one_at_a_time true at N 1 and false above it, and, above 1, its log holds no such
#       line. A pod that answers outbox_publisher false and null for both fields runs no outbox, as
#       layout split's api pods, and is asked for neither; at least one pod must run one. A run
#       without the flag stops on none of it and reports an older build's answer.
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
#       base /command-bar and for Rewrite and Define at its root, each at production's deployment and
#       tokens-per-minute ceiling, and calls the broker's stand-in with the run's other throwaway
#       token as its account token. People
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
#       Secret, and refuses those files over 1 MiB together), and one loadgen refuses stops up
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
#       The mix's routes: where --mix holds GET /api/v1/projects/{key}/membership or an access/person
#       route, each Dispatch server and migrate Job of a build that lists DISPATCH_ACCESS_ACCOUNTS
#       names the replay's service account in it (state.json access_accounts), after a rollout too; an
#       up with no --mix leaves it out, and the first replay-mix whose mix holds such a route rolls
#       Dispatch to it. A mix that holds GET /api/v2/repositories/{owner}/{repo}/forward-merge needs
#       --github-fake, since the GitHub and merge window stand-ins answer it.
#   cluster.sh seed --namespace NS [--embed-sample FILE | --embed-no-record WHY --stub-embed-latency D
#                   [--embed-query-delays FILE] --stub-embed-documents-latency D]
#       loadgen seed, seed-refs and seed-finish, then the template database dispatch_seed. A
#       database in the pod has its log from the seed's start to its end copied into the gzip file
#       stage-logs/postgres-seed.log, with its span (postgres-seed.json), as copy does. Given the
#       stub embedder's flags (replay-mix's, below), as tenfold --seed always gives them, it first
#       starts the stub embedder at those answer times (runner job stub-embed-seed, state.json
#       stub_embed_job) and rolls Dispatch to it, so Dispatch embeds the seed as it is written, and
#       seed-finish then waits up to 2 h (-embed-drain) for the embedding queue to hold no pending
#       row, stopping the seed with the count left, so the template, and each copy of it, holds the
#       seed's vectors. The stub embedder keeps running; replay-mix reuses it. On the run's own
#       Postgres pod, a database that holds data which the run did not make up is refused.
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
#   cluster.sh db-size --namespace NS CPU MEMORY [--pg-compute-class CLASS|none]
#                                                       Postgres resized to the Cloud SQL tier of
#                                                       CPU and MEMORY (Gi), on the same PVC, and on
#                                                       CLASS, by default the same ComputeClass.
#   cluster.sh redeploy --namespace NS --dispatch-commit SHA [--public-projects FILE]
#       Dispatch's image only (probed for
#       envoy-dispatch migrate as up probes it), then a reset, which starts it through its migrate
#       step for an image that carries one. On production's data nothing is reset. There, and before
#       every rollout and every replay-mix window on it, the copy must be complete and scrubbed by
#       this build's privacy rules, and each of its projects public in production by --public-projects
#       FILE (copy, below); else exit 1, and no server starts or stops. A run counts as
#       production's unless state.json records that its data is made up, or names no source of it
#       while the run's own Postgres holds no project.
#       With LOADTEST_CLUSTER_CHECKER set, that file becomes the run's stored-order checker for SHA
#       (Prebuilt binaries, below), so the steps after the redeploy check with SHA's renderer.
#   cluster.sh rollout --namespace NS --to-commit SHA [--to-image REF@sha256] [--public-projects FILE]
#       SHA's image released
#       onto the running copy as production releases a build: the image probed for envoy-dispatch
#       migrate; for one that carries it, its migrate Job (migrate-dispatch) run and waited for on
#       the copy's database while the old build serves, and a Job that fails stops the rollout,
#       naming the step's failure, with nothing rolled; then each Dispatch Deployment rolled in place,
#       dispatch-worker first and dispatch last under --layout split, each one pod at a time
#       (dispatch.yaml's RollingUpdate maxSurge 1 maxUnavailable 0, a new pod ready on /readyz for a
#       build with the step before an old one goes), with no scale to zero and no reset, so a
#       replay-mix window keeps its replicas and the clone's database through the roll (the
#       --rollout-at arm). Its record, <run>/rollout-SHA.json, is replay-mix's rollout.json (Output
#       files, below). With LOADTEST_CLUSTER_CHECKER set, that file becomes the run's stored-order
#       checker for SHA (Prebuilt binaries, below).
#   cluster.sh roll --namespace NS --dispatch-commit SHA [--public-projects FILE]
#       A rollout whose every pod is watched, for a roll inside an open-docs run: SHA's image is
#       probed and its migrate Job (migrate-dispatch) run as rollout does, and after a failure of it
#       the old pods stay. Then each Dispatch Deployment rolls in rollout's order: a new pod starts,
#       and once it has been ready for ROLL_HOLD_SECONDS an old one stops, so both builds serve
#       together; dispatch-listener follows, where the image changes. A SHA that already runs
#       replaces every pod all the same. <run>/rolls/<time>.tsv holds what a watch saw of each pod
#       until its removal: the crash check of the step it happens in passes a pod that the roll
#       removed and that never crashed. Exits 1 where the watch missed a removal. Refused, with
#       nothing changed, for a build that lists other settings of its migrate step,
#       access accounts or version pass than the running one (rollout can go there). It holds the
#       run's lock, so no reset runs beside it.
#   cluster.sh restore --namespace NS (--dump-bucket BUCKET | --dump-claim CLAIM) --dump-prefix dumps/<snapshot>/
#                      [--dump-key-secret projects/P/secrets/S/versions/N --dump-manifest-sha256 HEX]
#                      [--restore-service-account dispatch-copy-restore] [--jobs 4]
#                      [--accept-dump SNAPSHOT --accept-dump-reason TEXT]
#                      [--accept-private-projects FILE --accept-private-reason TEXT]
#       Loads a dump of production's dispatch database (agent-infra's dump Job writes one prefix of
#       the bucket per snapshot) into the run's database, or one that loadgen dump wrote: of a
#       seeded database, which the copy's source then records as a seed, or, with -of-copy, of a
#       scrubbed copy, whose restore keeps the snapshot and the dump of production that the copy's
#       source names and takes its own start as the build's, so that loadgen copy finds the scrub
#       done and only multiplies. Before the load it refuses a copy that other scrub rules than this
#       loadgen's made; its last log line names the copy's id and the flags that loadgen copy must be
#       given again. For the copy's Postgres pod it stops
#       Dispatch and both listeners, makes database dispatch empty, creates the restore Job
#       (manifests/restore.yaml: one pod of the Postgres image, as the restore identity's
#       ServiceAccount, the one account of the namespace that may read the bucket, with the dump's
#       prefix alone mounted read-only through the Cloud Storage FUSE CSI driver; --dump-claim CLAIM
#       mounts a claim of the namespace whose root holds the dump's manifest.json and parts in place
#       of the bucket, --dump-prefix is then only the name that the copy's source records, and a
#       sealed dump needs the bucket), copies the run's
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
#       With --dump-key-secret and --dump-manifest-sha256 the prefix is a sealed dump's,
#       sealed/<snapshot>/, whose objects are encrypted with a customer-supplied key. The Job then
#       mounts no bucket: loadgen restore reads the key from that secret version and the objects from
#       Cloud Storage as the restore identity, and writes no row to a file. The pod resolves both APIs
#       to Google's private API address, the one the namespace's egress reaches, and trusts the
#       root certificates of the machine that runs cluster.sh ($SSL_CERT_FILE, else
#       /etc/ssl/certs/ca-certificates.crt), since the Postgres image holds none.
#       loadgen restore refuses, before it loads anything, a manifest that lacks a field, has another
#       format or names other masked columns than the masking decision's, a part whose SHA-256 or
#       size differs (naming it), a dump whose snapshot is more than 24 hours before the restore's
#       own start, which starts the copy's build, printing both times, a dump whose TOC names no
#       PostgreSQL version, or another major.minor than the server runs (naming both, since a run
#       counts only on the source's version), and an extension the dump
#       creates that the server does not offer; it then creates the dump's extensions, loads the
#       parts in the manifest's load order and records the dump, with the restore's start, as the
#       copy's source in the database. restore deletes its Job, records the dump's snapshot, the
#       restore's start and the database's size in state.json, prints both times and the size, and,
#       on the pod, refuses a restored database that the claim up sized
#       (--source-size-gib, --claim-multiple) cannot hold at that multiple with 30% free. Its log is
#       <run>/logs/restore.log. A restore that fails leaves state.json's restore unfinished, which
#       copy refuses; one that succeeds leaves the dump's snapshot, which copy reads in place of
#       --recovery-point. --accept-dump SNAPSHOT --accept-dump-reason TEXT takes the dump whose
#       manifest gives that snapshot_time, and no other, however old it is; state.json keeps both, the
#       copy after it takes the same source by them, and the report prints the age with the reason
#       beside it. --accept-private-projects FILE and --accept-private-reason TEXT are copy's
#       (below): restore refuses a bad one before it changes anything and, once the dump is loaded, a
#       key that the database does not hold, and records how many projects FILE lists and TEXT.
#   cluster.sh copy --namespace NS --private-projects none --public-projects FILE
#                   [--multiple M | --baseline-documents N --baseline-comments N --baseline-asks N]
#                   [--recovery-point RFC3339-UTC [--build-start RFC3339-UTC]] [--resume] [--mix FILE]
#                   [--title-check-accept LIST] [--index-allowance DURATION] [--migrate-image REF@sha256:DIGEST]
#                   [--unindexed-documents N]
#                   [--accept-private-projects FILE --accept-private-reason TEXT]
#       Makes production's data at a multiple on the run's database -- the copy's Postgres pod,
#       which restore loaded, or the database outside the pod that up named -- and ranks both the
#       source and the copy, in five steps, every loadgen step run in the runner pod, which
#       composes the database's DSN from its own secretKeyRef env (no part of the login is on a
#       command line): (1) the target guard (again, since copy may run in a later shell than up),
#       then both listeners at one replica, the buckets provisioned and ENVOY_NOTIFICATIONS read, as
#       before every start of the copy's Dispatch (restore stops them, and up on a database outside
#       the pod never starts them);
#       A restored dump first runs the target image's migrate Job behind that guard, unless this
#       database already has its successful migration record. A missing or disabled step, or a
#       failed Job, refuses the copy before ranking or multiplication. Image-migrated copies
#       run copy-fills after multiplication and require all five search_items counts to match
#       before Dispatch starts; seed-finish then waits on the live schema.
#       (2) the source's ranking -- loadgen copy -make-rank-copy makes dispatch_rank, a file copy of
#       the source on the same server, the guard checks it, dispatch-rank (manifests/dispatch.yaml
#       rendered a second time with DISPATCH_NAME=dispatch-rank on dispatch_rank, and with
#       DISPATCH_ROLES=api,rooms on every layout, since the source is not scrubbed yet) is applied,
#       refused unless the applied Deployment has the run's image, those roles, the ranking copy as
#       its database, the run's stand-ins as its destinations and the run's Secrets alone, scaled
#       to one and waited on, loadgen copy -rank -rank-side clone runs through it, then dispatch-rank
#       is scaled to 0 and deleted and loadgen copy -drop-rank-copy drops dispatch_rank, whose disk
#       the multiply needs. An image that lists no DISPATCH_ROLES is refused before the ranking copy
#       is made. A copy that ends while dispatch-rank is up reads the log that its pod keeps into
#       <run>/logs/dispatch-rank.log and deletes it. restore and copy refuse a Postgres pod that
#       writes its log anywhere but its private volume, then set role dispatch's log_parameter_max_length and
#       log_parameter_max_length_on_error to 0 in the Postgres pod and read them on new connections,
#       to dispatch and to dispatch_rank, so its log holds no statement's parameters; a statement's
#       own literals and an error's detail stay in it; (3) the multiply, loadgen copy at
#       --multiple M, or, without it, at the smallest whole multiple that brings every kind the copy counts to its floor, ten times its count of
#       2026-12-01 (the --baseline-* counts of documents, comments and asks are read from
#       production and have no default; the other kinds' counts are the baseline of 2026-12-01), with
#       -private-projects none, resumable through public.loadtest_copy_progress under the run id,
#       and refused before it writes when the chosen multiple is above the --claim-multiple up
#       sized the claim for; with --mix FILE, the mix a later replay-mix runs, the multiply takes
#       its named day (source.from to source.to) as the copy's write-target window
#       (-write-targets-from, -write-targets-to), as tenfold's copy does; when that day ends after
#       the snapshot, the census takes the last full UTC day before it, and copy.json's
#       write_targets.asked keeps the day given; a copy with no --mix takes the 24 hours before the
#       snapshot;
#       (4) scale the copy's Dispatch up (one replica), wait until it serves,
#       then loadgen copy -probe-projects through it and loadgen seed-finish, whose first wait is
#       the search upkeep's first count of every window and issue; (5) loadgen copy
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
#       time the copy is ready. Step 5 also writes copy-steps.json: the restore's stages and the time
#       each step of the multiply ended (public.loadtest_copy_progress), from which the report's
#       fill section times the fill. A missing or malformed flag is refused by name before any
#       step. While the restore and the multiply write, max_wal_size of the copy's Postgres pod is a
#       twentieth of its claim, at most 32GB, so that a checkpoint is not due every few seconds; before
#       Dispatch starts on the copy it is production's again, and copy and replay-mix refuse a Postgres
#       whose settings are not its tier's. A refused target guard ends copy with the guard's message, exit 1, and no Dispatch
#       scaled above 0. copy creates and deletes no database but dispatch_rank.
#       --private-projects takes none alone: the copy finds by itself the projects that the restored
#       database marks private. --public-projects FILE is what public-projects.sql printed on
#       production in the last 24 hours: when it was read, and the keys of the public projects. Where
#       FILE also gives count, the number of keys, or created_at, a time for each key, its list must
#       fit them. Step 2,
#       step 3, and each command that starts a server on the finished copy or a window of it refuse a
#       copy with a project that is not in FILE: production closed it since the recovery point, so its
#       text stands in the copy unscrubbed. The refusal gives the number of such projects, no key, and the
#       command that deletes the copy; nothing deletes it by itself. A project that only production has
#       stops nothing. On production's data (a restored dump, or a database outside the pod that no
#       restore loaded) a call without FILE is refused; a made-up seed needs none.
#       --accept-private-projects FILE lists projects, one key a line, that the copy keeps, unscrubbed,
#       though production has closed them since the recovery point or closes them before the copy ends;
#       --accept-private-reason TEXT says why, and holds no key of FILE. The two are given together or not at
#       all. Every other project that is not public is refused as before. A key that is no project key,
#       stands twice or is not in the database is refused, one that is public still passes, and no
#       message, log or argument holds a key: copy.json records how many projects FILE lists, how many of
#       them are not public, and TEXT. Every command that takes --public-projects takes the two flags
#       too, and each command on a copy needs the list and TEXT that the copy was made with; only a copy
#       that loadgen copy -scrub-only ended with none takes its first list from the run that multiplies it.
#       --accept-scrub-rules DIGEST, on the same commands, lets a finished copy pass that was scrubbed by
#       other privacy rules than this build's, where DIGEST is the whole digest that the copy holds. The run
#       keeps it for each later check of the copy, and each report names both digests.
#       Where --resume finds the multiply
#       ended, or waits for one that still runs, copy holds the copy to that list and to this
#       build's privacy rules, as start --reuse-copy does (below), before it starts Dispatch.
#       --title-check-accept LIST passes
#       the multiply's -title-check-accept: comma-separated table.column or schema.table.column
#       entries, each a column the multiply's title check named, holding a person's own public
#       text, which a resumed copy then goes on past (README.md, the title check); any other value,
#       '*' among them, is refused by name before any step. --index-allowance DURATION (such as
#       12h) is the time the multiply's work after its last replica may take together (its index
#       builds, the display trees, search_items and the vacuum), which its check against the Job's
#       deadline adds to the replicas left; without it the check leaves that work out.
#       --migrate-image REF@sha256:DIGEST is an image whose migrate step gives the object pass's reads
#       more time, for a copy whose tables may take them past the server build's own limit. The
#       server image's own migrate Job runs first, and only where it fails at that limit, or fails
#       with a last result that nobody could read, does the Job migrate-image-<deployment> of this
#       image run, then the server image's own again (migrate-again-<deployment>), all within one
#       --migrate-deadline. state.json keeps the image
#       (migrate_image), and each Job's record names the image it ran, its time and its error.
#       The runner leaves copy.json,
#       copy-steps.json, census-<snapshot>.md and the two rankings in its step directory /work/copy;
#       the Job has no Dispatch credential, so replay-mix writes them to the Job's log rather than uploading
#       them. --resume skips the source's ranking when it is already in /work/copy and runs the
#       multiply again (which itself resumes). A database in the pod has what Postgres's private
#       log gained from the copy's start to its end copied into the gzip file
#       <run>/stage-logs/postgres-copy.log: each error whole with its CONTEXT, every other entry cut
#       after 4352 bytes, and no STATEMENT or DETAIL entry; the log's last line counts what that
#       leaves out of the bytes read. At its end
#       the copy writes its span (from, to, and the log or why
#       there is none: postgres-0 was replaced or restarted, its log was cut, its volume is full, or
#       its bytes did not come back whole; left_out, and how many entries of each kind of message
#       and lines that name each function in a CONTEXT the log held) into postgres-copy.json, each put into the runner's
#       /work/stage-logs where its /work has room (as replay-mix's postgres.log); replay-mix links
#       them into its step in the runner, where judge-input counts each stage's statements of 1 s or
#       more, or finds them unmeasured with the span's reason. postgres-copy.log, which may quote the
#       database's text, stays in the runner when the step's files leave it.
#       On a database that came from a dump, from the restore's start and in each later command of
#       that run (copy, next, replay-mix, tenfold --take-over, tenfold --from-snapshot), a statement
#       or a pod's command that fails prints its class, exit status, stage and time and the path of
#       its private log, since what it said can quote the database. On the made-up seed it prints
#       what it said.
#   cluster.sh probe-visibility --namespace NS [--run ID] private|public
#       Makes PROBEA and PROBEB of the run's copy, which copy leaves public, private or public, on
#       either database, behind the target guard (loadgen copy -probe-visibility), and prints what
#       each is, in the private log on a database from a dump. Dispatch reads it on every request, so
#       its servers go on without a restart. A copy
#       that lacks either project is refused, no other project changes, and the command can be
#       repeated. While any project is private Dispatch takes other branches for every statement that
#       asks what a caller may see, and production has no private project, so the two are private for a
#       replay with --probe alone.
#   cluster.sh replay-mix --namespace NS NAME --mix FILE --rate-multiple R --session-multiple S
#                 [--registered-session-multiple G] [--share S] [--plan FILE]
#                 --mix-hour day|peak|HH --duration D [--warmup D] [--probe both|one]
#                 [--hot-set-relations FILE] [--graph-bound KIND>N|KIND>=N --graph-kinds FILE]...
#                 [--create-project KEY] [--public-projects FILE] [--report-note TEXT]... [--tree-fill-wait D]
#                 [--goroutine-interval D] [--production-peak FILE]
#                 [--schedule FILE [--schedule-start-minute N]]
#                 [--merges-per-day N [--merge-views N]]
#                 [--ci-lane serve [--ci-backfill-commit SHA [--ci-backfill-image REF@sha256 --ci-backfill-check FILE]]]
#                 [--db-reading NAME:EDGES:LIMIT=FILE]... [--pod-clocks on|off]
#                 [--fault-delay '<METHOD> <route>=<duration>'] [--fault-plant '<METHOD> <route>=<key>']
#                 [--kill-at OFFSET --kill dispatch-pod|outbox-holder]
#                 [--rollout-at OFFSET --to-commit SHA [--to-image REF@sha256]]
#                 [--fleet SHAa:N,SHAb:N [--fleet-image SHAa=REF,SHAb=REF] [--drain-at OFFSET --drain SHA]]
#                 [--rollback-after-ddl SHA [--to-image REF@sha256]]
#                 [--mix-change 'move F <METHOD> <route> -> <METHOD> <route>' | 'add ...' | 'leave-out <METHOD> <route>' | 'redraw ...']...
#                 [--mix-top-up FILE] [--mix-items FILE] [--agent-sessions FILE] [--search-header NAME=VALUE]
#                 --embed-sample FILE | --embed-no-record WHY --stub-embed-latency D [--embed-query-delays FILE] [--production-answers FILE] [--production-tables FILE]
#                 --stub-embed-documents-latency D [--webhook-rates FILE [--webhook-hour HOUR|peak] [--webhook-rate-multiple N] | --webhook-no-record WHY]
#                 [--background-multiple M --phase-duration T --embed-pending N [--phase-mix FILE]
#                  [--background-base FILE --phase-pending P]]
#       For a run whose copy is up (its Dispatch scaled above 0), on either database. Replays
#       the saved day's mix FILE (loadgen mix-fetch) against the copy inside the run's Job, into
#       steps/NAME. --schedule FILE applies the saved hour's minute factors only to the measured
#       run, starting at --schedule-start-minute N (0..59, default 0); the pre-window phase is
#       unchanged. Before any resource is made it checks the schedule's schema, 60 counts,
#       60 factors and positive total, refuses a missing or malformed file, a start minute without
#       a schedule, a window past the hour's end, --mix-hour day or a numeric hour unlike the
#       schedule's, and has the run's loadgen refuse what loadgen run would, once: replay-plan
#       -source mix on the copy's copy.json (an incomplete file, counts, factors or busiest minute
#       that disagree, an hour outside the mix's day, a --mix-hour peak whose busiest hour is not
#       the schedule's). --mix is a day's capture (schema 1, loadgen mix-fetch) or a load by agents
#       (schema 2, loadgen mix-agents), which states its one multiple, hour and schedule:
#       --rate-multiple and --session-multiple are both that multiple, --mix-hour is peak or that
#       hour, --schedule is the file of its SHA-256 (refused for a mix that names none, that of a step
#       after the judged hour), and --registered-session-multiple is refused.
#       --share S (more than 0 and at most 1, default 1), for a load by agents alone, multiplies the
#       planned rate of each of the window's requests and webhooks; it changes neither the sessions,
#       the Legion daemons' stand-in nor the pre-window phase, and a run at less than 1 passes no
#       load. --plan FILE is what loadgen replay-plan -source mix printed for the window's flags and
#       the copy's copy.json. A missing FILE stops the command before anything of the run is made. Before
#       anything of the replay is started, the phase before the window included, loadgen replay-plan
#       -plan compares FILE with the plan of this command's flags on the copy's record; at a difference
#       it names each input (the share, a multiple, the mix, the copy) and the entries, and the command
#       stops. The window's loadgen run compares FILE once more. The step keeps FILE under plan/, and
#       summary.json's mix.plan_sha256 is its SHA-256, empty without one. A tenfold that makes its copy
#       has no copy.json to plan with at its start: hold it with --hold-before-window and give --plan to
#       next -- window. --warmup D (default 30s, at most 30m) is how long the load runs before the window that is
#       read; the webhook sender runs through both, until loadgen run ends, and an OFFSET below counts from the warm-up's start.
#       Each is checked before anything of the run is made. It applies the headless Service
#       dispatch-pods so the sampler reaches each Dispatch process on its API port, 8766, where Dispatch serves /metrics, follows
#       each Dispatch pod's log for its life (loadgen server-log-read in the pod, into the gzip file
#       <step>/final-metrics-<pod>.log, a pod a rollout or kill replaces its own file; a follow that
#       brings no line while the pod logs on starts again from its last line, and the run's log says
#       how often), starts the per-process sampler (loadgen scrape-processes) and loadgen
#       pg-statements (statements and the lock waits and, with -meaning-graphs -bound of each
#       --graph-bound as given, the meaning graphs' state) at the window's start, runs loadgen run
#       -source mix with the mix, the copy's copy.json and the copy's DSN, sends pg-statements its
#       SIGTERM at the measured window's end before the drain, keeps every Dispatch process up for a
#       drain of 60 s and two scrape intervals, writes pods.json, lists every pod of the run and
#       records each pod the cluster disturbed (disturbed-pods.json, below), stops the sampler,
#       writes <step>/images.json and runs loadgen fleet-peers (the copy's DSN) for
#       <step>/fleet.json, stops each Dispatch pod, so its log holds its whole life, copies what
#       Postgres's private log gained since before the replay's run (a database in the pod) into
#       <step>/postgres.log, as copy does, and puts the log into the runner's step
#       directory where the runner's /work has room for it beside 1 GiB spare (judge-input counts
#       its statements of 1 s or more), with its span postgres-window.json (from, to, and the log
#       or why there is none, the reason judge-input gives where the log is missing), collects
#       the step's files, and,
#       where the database is the copy's Postgres pod, writes the database's CPU over the window,
#       db-cpu.json, from the Postgres container's cgroup samples (loadgen pod-cpu; a database
#       outside the pod has its CPU read from Cloud Monitoring by the judge), then runs loadgen
#       judge-input and loadgen job-files in the runner so the judge's input, the run's mix (as
#       judged-mix.json, its routes' keys left out, where loadgen judge finds it with no -mix), fleet.json, copy.json,
#       db-cpu.json, layout.json, rollout.json, hub-store.json, the background counts, the final
#       metrics lines and envoy-processes-window.jsonl.gz (each Dispatch process's series at the window's edges)
#       reach the Job's log; on a copy of a seed the files that can quote the copy's text or an
#       error's words go with them (REPLAY_SEED_LOG_FILES, the pre-window phase's among them), and on
#       a copy of a dump they stay in the step's directory; layout.json, rollout.json, hub-store.json and the run's cgroup.jsonl
#       go into the runner's step directory first, where judge-input reads them. The
#       judge is no cluster.sh command: loadgen judge, in the issue pod, reads that log and gives
#       the verdict (-floors tenfold for the ten-times run). With --probe both|one it
#       passes -probe to loadgen run (the access probe). Before it starts anything it holds the copy to
#       the window (loadgen copy -check-visibility, on either database): with --probe, a copy whose
#       PROBEA and PROBEB are not both private is refused; without it, one that holds any private
#       project or any limited member (people.member_kind restricted). loadgen names the projects and
#       counts the members: in the output, or in the private log on a database from a dump.
#       Each refusal names the probe-visibility command. --hot-set-relations FILE (one relation a line, # a
#       comment) goes into the step directory and to loadgen pg-statements -hot-set-relations,
#       which sizes each listed relation at the window's start. Each --graph-bound is a kind's
#       exact-read bound in the server's build, as loadgen meaning-bounds prints it, KIND>N or
#       KIND>=N, paired with --graph-kinds FILE (loadgen meaning-bounds -out's JSON record, whose
#       key, column and predicate match each graph to its kind); graph-walkable and pg-statements
#       refuse a missing --graph-kinds, a kind they do not know, or a catalog holding a kind given
#       no bound. With none, pg-statements reads no meaning graph, and the step's meaning-graphs.json,
#       which job-files ships, records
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
#       that fails stops the run's loadgen jobs and the run, naming the step's failure; --fleet runs
#       two builds, each a dispatch-<short sha> Deployment of SHA's image at N replicas behind the
#       one dispatch Service, each started with its own probe, migrate step, setting and readiness
#       (the migrate step, above), a failed step stopping the run before the window, and --drain-at
#       scales the build of --drain's SHA to 0 at its offset. Each offset counts from the start of
#       the load, which loadgen run sends once it has made its lists from the copy (and, beside a
#       neighbour load, once that load has started, which fixes the window). The run waits at most
#       REPLAY_LISTS_SECONDS (3600 s) for the lists: past that it stops loadgen run and fails, with no load
#       sent. Where loadgen run ends during its lists, no arm fires;
#       --mix-change is loadgen run's repeatable -mix-change: each change of the saved mix is applied
#       in order; 'redraw <METHOD> <route> max-bytes=N|max-issues=N' bounds the projects a list route draws.
#       'leave-out <METHOD> <route>' sends no request of that route, and the report lists it as left out.
#       'move F GET <route> -> GET <route>[?query] without=<field>[,<field>]' moves only the requests
#       whose query names none of the fields, and no load starts where the server lacks the new route.
#       'add POST /api/v1/issues|PATCH /api/v1/issues/{key} like <METHOD> <route> [callers=<kind>]
#       one-project[=KEY] per-hour=N|share=F' adds issue creates or board moves in one project, KEY or
#       the one with the most creates; a run with such a line passes no load at ten times.
#       --registered-session-multiple G, at most S, registers G times the mix's sessions with the
#       listener, each with a consumer of its own on the bus, in place of S times.
#       With G below S, and for a load by agents whose agents.registered is below its agents.target,
#       each replay starts session-list and points only Dispatch at its Service.
#       The driver and probes keep the real listener.
#       A shared roster file gives both the driver and proxy the registered and added ids.
#       Authors with the most planned writes register first, and their target pools are narrowed.
#       Polls and readers use all ids, but session writes and addressees use registered ids.
#       A production copy refuses added ids without events, while a seed records its shortfall.
#       The judge reads Dispatch's own list.
#       Daemon writes retain their credential ids and are counted separately without a gate.
#       No up flag starts this proxy.
#       --mix-top-up passes the file of read and write rate floors to the same replay generator.
#       --mix-items FILE, plain or .gz, is the items of production's requests in the mix's own hour,
#       mix-items-<day>T<HH>.json of loadgen mix-fetch -whole-hour: the generator draws whole addresses
#       from it. It holds production's keys, so the runner keeps it with mode 600, no part of it
#       goes to the Job's log, and run-job gives it a Secret of its own.
#       --agent-sessions FILE is what each session sent in that hour of production, without its id
#       (loadgen run -agent-sessions): the requests of agents then come from as many sessions as
#       production's, each with its own rate. Without it they all come from one session.
#       --search-profile FILE is an aggregate profile of production's search texts: loadgen
#       search-prepare draws the window's texts from the copy to fit it before any load, and stops the
#       run where the copy lacks a class of them. --search-replace-missing, for a trial on a seed
#       alone, takes the nearest class there is and counts it.
#       --search-header NAME=VALUE puts one more header on the replay's searches, to measure a way of searching that the server takes only on request.
#       --create-project KEY passes -mix-create-project KEY to the measured mix runner.
#       Only issue creates move to KEY. Provision that copy project and its memberships before
#       the window. Empty keeps the original spread. The pre-window phase is unchanged.
#       --report-note TEXT, repeatable, one line each, is kept in state.json (report_notes) and
#       passed, in order, to loadgen judge-input -report-note, so the report states each as a line
#       under REPORT.md's header and in report.json's notes; a note decides nothing.
#       --db-reading NAME:EDGES:LIMIT=FILE, repeatable, runs FILE's one read-only SQL statement (at
#       most 64 KiB) at EDGES (start, end or start,end) of the window, in a read-only transaction
#       under a statement_timeout of LIMIT (a Go duration, at most 120s), as NAME (a-z, 0-9 and
#       '-', each its own): FILE goes into the runner as <step>/db-readings/NAME.sql and loadgen
#       pg-statements takes it as -reading, binding $1 to the window's start, $2 to its end (the
#       start at the start edge) and $3 to the start edge's pg_current_snapshot() xmax. It keeps
#       each edge's columns and rows, or not_run, timed_out or failed with the reason, in
#       <step>/db-readings.json, which job-files ships on a copy of a seed, and the judge reports each as a line
#       deciding nothing. A malformed value, a missing or empty file, a name given twice and a
#       database that came from a dump, whose rows must not reach the Job's log, are refused before
#       anything starts; after the drain the run waits for pg-statements to end.
#       --pod-clocks on starts a holder-local observer before load, brackets every Dispatch
#       container's date with Postgres clock_timestamp reads and verifies its UID/container identity
#       after each exec. Its watch samples replacement instances; after the drain it samples the
#       survivors. pod-clocks.json keeps every attempt, census and watch error. Missing evidence
#       leaves the separate shared-burst clock-adjusted check unmeasured; existing R3 stays as read.
#       Before the Legion stand-in, the pull request subscribers and the pre-window phase start, the
#       run waits for the copy's display tree fill to finish, so the window starts warm, as
#       production's does: every 30 s it reads loadgen tree-fill (the fill at the display tree
#       version of the build that started last done, through the copy's DSN) and the Dispatch pods'
#       logs (the fill's finished line, else its rows_left and rows_per_second, which it logs). A
#       copy whose fill finished returns at once. --tree-fill-wait D, a Go duration, bounds the
#       wait; by default it is the copy's ready time (copy.json's ready_at; for shape --base-build, its
#       finished_at where it names no ready_at) + 24 h, the latest start the campaign gives a run, less
#       --duration, what --warmup adds to its default and a slack of 1 h (the bound of
#       loadgen background's count at the window's start, the longest step after the wait) plus
#       --phase-duration with --background-multiple. At the bound the run starts anyway. The wait writes
#       <step>/tree-fill-wait.json ({ended: finished|bound|none, waited_seconds, bound_seconds,
#       rows_left, version}), which state.json keeps as tree_fill_waits.<NAME> and the report gives.
#       --goroutine-interval D (at least 5s, the default) is how often loadgen run reads each
#       Dispatch pod's goroutines, a read whose cost to that pod grows with their number.
#       --rollback-after-ddl starts SHA's server on the head-migrated copy after the run, with its own
#       probe, migrate step, setting and readiness (a failed step stops the run), and reports
#       whether it serves (its /readyz or /healthz answer, or the refusal it logged: on a database
#       from a dump, that refusal's class and private log). images.json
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
#       same shape; stub_embed_documents). --embed-query-delays FILE, beside --embed-no-record alone,
#       gives a stated answer time production's spread: each successful query call also waits a draw of
#       FILE (loadgen stub-embed -query-delays), one whole number of microseconds a line, the first line
#       optionally the word pairs. A FILE with no such line or with any other line is refused before
#       anything is made; stub_embed.query_delays keeps its SHA-256 and its count of lines, all of them
#       counted, never its times, and a run that reuses the seed's stub embedder is refused with
#       another FILE. The stub embedder answers behind the Service stub-embed, its certificate
#       in ConfigMap stub-embed-cert; and rolls each Dispatch Deployment to the embedder
#       (DISPATCH_EMBEDDER=azure at the host that made the copy's vectors, or
#       https://stub-embed.<namespace>.svc where it holds none, SSL_CERT_FILE its certificate), so
#       the window embeds in production's form. Each such pod resolves that host to the Service, and
#       its container embedder-host ends it before Dispatch starts where the host leads elsewhere. A
#       copy whose vectors carry more than one identity stops the run, with the count of each. The
#       vectors are counted by identity before that roll and after the servers stop
#       (<step>/vectors-before.json, vectors-after.json). The stub embedder stops at the
#       run's end. A run of a copy with --github-fake holds, from before the pre-window phase to the
#       run's end, the copy's sessions subscribed to pull request topics, whose pull requests the
#       listener owes merge-state reads of: loadgen pr-subscribers in the runner pod, on the
#       listener's token by file, holding production's peak of subscribed pull requests and their
#       sessions on the named day (the binary's pr-subscriptions-2026-11-30.json) times M (the
#       run's --background-multiple, else the copy's multiple) on the seeded heads, its record
#       <step>/pr-subscribers.json; a job that registers none stops the run, naming its log.
#       --webhook-rates FILE (loadgen webhook-rates' file, the named day's deliveries to
#       production's listener; it needs --github-fake) runs loadgen webhooks through the warm-up and
#       the window, to the end of loadgen run, whose start-up and end take no fixed time: its -duration
#       is the longest that loadgen run may take, and it is sent its SIGTERM once loadgen run has ended,
#       with any exit status, or once the command ends before that; it then sends nothing new, waits
#       up to 30 s for the answers in flight and writes its record. One that ended by itself before
#       is named in the log. It reads what waits for Dispatch's intakes on the copy's NATS (-nats). It
#       sends at the hour and the multiple that the next paragraph gives, signed with the listener's
#       secret (state.json secrets.github_webhook_secret, on the job's standard input), each delivery
#       naming a seeded head, those that owe a merge-state read at the day's shares of the subscribed
#       pull requests (-subscribed <step>/pr-subscribers.json), into <step>/webhooks.json. The sender
#       is the only producer of what CI verify and the intakes work on, so a run of the pre-window
#       phase on a copy with --github-fake needs --webhook-rates, or --webhook-no-record WHY, the
#       words that state why the run sends none (its day holds no delivery, or shape, which refuses
#       --webhook-rates, runs it), which the log gives as they are; a run without the phase, a
#       control or a reduced one, may leave both out.
#       --webhook-hour HOUR|peak and --webhook-rate-multiple N, each only with --webhook-rates, give
#       the deliveries an hour and a multiple of their own, since GitHub's deliveries do not follow
#       the number of agents: peak with 10 sends ten times the day's busiest hour of deliveries, its
#       total shared among the events by the whole day's counts. HOUR is a UTC hour, 00 to 23, each
#       event at its own count of that hour, and N is a number above 0. Without them the deliveries come
#       at the hour of a load by agents, or for a day's capture at --mix-hour, whose peak is then the
#       deliveries' busiest hour, and at --rate-multiple. The pre-window phase takes --webhook-hour
#       too, and keeps its own multiple, --background-multiple.
#       --production-peak FILE (loadgen production-peak's file: production's busiest hour of the
#       24 before the dump's snapshot and the listener's peak live sessions) goes into
#       <step>/production-peak.json, where judge-input reads it for the report's line beside the
#       run's rate and sessions; it decides nothing. A missing, unreadable or malformed file is
#       refused before anything is made.
#       The named day: --embed-sample and --webhook-rates are of the mix's named day (its
#       source.from to source.to), and so is each sample up kept the day of (state.json
#       named_days, up's help); one of another day, or a state.json that records none, is refused
#       by name before anything of the replay is made. For the mix of a step after the judged hour it
#       is the judged hour's UTC day, which the copy's samples are of; --webhook-rates stays of the
#       mix's own.
#       --background-multiple M (1 to 100; it needs --phase-duration T, --embed-pending N, a copy
#       of --layout split and a --github-fake, since with no GitHub App Dispatch binds no
#       delivery intake) is at most the copy's multiple, read from
#       the runner's /work/copy/copy.json before anything of the replay is made, since the phase
#       writes each of its items to M replicas; a larger M is refused, naming both.
#       Beside a --mix that is a load by agents it needs --phase-mix FILE, the capture (schema 1) whose
#       writes the phase replays, at the load's hour, and --webhook-rates is then of the named day of
#       both. It
#       runs the pre-window phase before the window, each step stopping the run on a failure, naming
#       it: step 0 drains the work the copy left owed in each loop the phase feeds, one read of each
#       live document the compaction sweep owes through Dispatch (one deleted or with no document
#       row is counted apart, and so is one whose read answers 410, or 404 in a project the agent
#       token does not see, as step 1 counts them, each left to the server's hourly sweep), each
#       loop beginning within its step 1 bound, or its begin bound where the server holds the work
#       back until it is due (the compaction sweep's documents), and then within twice the time its
#       first minute of draining's rate gives its work, then waits for the embedding queue to come down to N
#       pending rows, above step 0's floor (-embed-floor): on a copy of a seed, whose seed was
#       embedded before the copy (cluster.sh seed above), 0; on a copy of a restored dump, 1,000 rows, or, with --background-base,
#       the larger of that and four times --phase-pending P, the pending rows the base's phase
#       added to the queue at multiple 1 for T. P is the base run's background-start.json's
#       embedding_at_raise.pending less its background-held.json's embedding.pending, given by
#       hand since the base file holds the queue at step 5 and not at step 2; and reads each loop's count B
#       (loadgen background -phase before); step 1 drains each loop the phase feeds by the server's
#       own path, each within its bound, 15 minutes in all, the search upkeep's marks at or below
#       the largest id at its start and the compaction sweep's live documents (-phase drain), then,
#       after every other drain, the check states settler until no issue holds a mark of it due now,
#       read at 0 twice, since every Dispatch pod settles and the other drains feed it; step 2
#       holds the Legion daemons' stand-in's publishing (POST /loadgen/publishing?mode=hold),
#       scales dispatch-worker to 0 and reads R
#       (-phase held); step 3 replays the mix's writes for T at --mix-hour, each sent
#       M times at its offset to a different replica (loadgen run -phase-copies M, with the merges driver under
#       --merges-per-day, which tells the GitHub fake of each merge, -github-fake), and, with
#       --webhook-rates, each delivery M times, at --webhook-hour where it is given (loadgen webhooks
#       -phase-copies M), into <step>/phase/, while the Legion stand-in publishes the day at
#       multiple 1 for T, each message M times (mode=phase&copies=M&for=T), and holds the
#       stand-in's publishing again once they end. T counts from the start of the phase's load, for
#       whose lists the run waits as it does for the window's. state.json's phase_writes gives that
#       start by NAME, from which the copy holds the phase's writes; a run that ends before the
#       phase's load does stops that load and says so. The phase runs no step 4: no
#       open-documents drive holds the copy's documents, no api or rooms pod is stopped and no
#       sender is probed for receipts. Step 5 raises
#       each re-mark loop by M × max(B, R) − R and step 6 counts the start (-phase start -before
#       -held -multiple M, the start's count of the window); step 7 scales dispatch-worker back up
#       and the Legion stand-in's publishing to the run's multiple (mode=window),
#       and the window starts. <step>/phase.json keeps M, T, N, the floor and why (embed_floor,
#       embed_floor_why) and the stub embedder's answer time
#       as state.json records it (stub_embed), with an empty list of pods and no cutoff, so the
#       judge emits no stop or room line; --background-base FILE (a run at
#       multiple 1's background-start.json, for M above 1) goes into <step>/background-base.json,
#       each loop's base. Each run writes
#       <step>/layout.json, and logs, as the window starts, `kubectl get deployments,pods
#       -l dispatch-loadtest/run=RUN -L dispatch-loadtest/deployment,dispatch-loadtest/api -o wide`
#       and, apart, Service dispatch's EndpointSlices with each endpoint's pod;
#       under --layout split it refuses --fleet and --rollback-after-ddl, which run a build as one
#       Deployment of every role.
#       On a copy of a seed (the runner's /work/copy/copy.json's source.kind, read before anything
#       of the replay is made), which holds no backlog of stored pull requests, the run stages one
#       pass of delivery reconcile's attribution: loadgen run, given -attribution-stage 120 and
#       production's merge window repositories, writes 120 stored pull requests into the copy as its
#       window opens, after the warm-up, all crediting one seed issue of no repository, which the
#       reconcile's next pass, at most five minutes on, moves to nobody inside the window in 120
#       events, one outbox lane, committed in portions of 100; after the window loadgen attribution-passes
#       writes <step>/attribution-passes.json, the window's attribution passes and the staging, and
#       the run names the attribution part (-step-parts). That pass runs only on a copy with
#       delivery settings and a GitHub App, so a run on a seed with no --merges-per-day or on a copy
#       with no --github-fake is refused before anything is made.
#       The CI lane (cilane.sh): after the copy is up and before anything of the window, every run
#       reads the copy's CI lane through loadgen ci-lane in the runner, behind the copy target guard,
#       a refusal of which stops the run before load: the view ci_lane_serving, the generation, op
#       and id of the latest row of ci_lane_controls (which the copy keeps as production holds it)
#       and how many rows ci_check_runs holds (the copy keeps none of production's CI record), the
#       reading that loadgen background takes too. With --ci-lane serve (it needs --github-fake and
#       the copy's Postgres pod, and is refused otherwise before anything is made), or where the
#       copy serves the lane as restored (outside the pod, where the run cannot switch it, that stops
#       the run before load), the run switches the lane as an operator switches production
#       (docs/site/src/content/docs/dispatch/server/ci-lane.md), each command envoy-dispatch of the
#       build in a Dispatch pod, whose /healthz must name the measured build's commit, else the
#       switch is refused before anything changes: ci-lane suspend where the latest control is an
#       activation; fixturebuckets -ci-evidence makes the streams ENVOY_CI_COPIES and
#       ENVOY_CI_RECEIPTS with their consumers on the copy's NATS, each stream's byte limit a hub
#       pod's whole claim; the copy's listener rolled to ENVOY_GITHUB_CI_COPIES=on, so it copies
#       each CI delivery onto GitHub's lane as a serving production listener does, and binds its
#       durable listener-ci-repairs on ENVOY_NOTIFICATIONS, which the run reads (up to
#       CI_REPAIRS_READS, 10, reads 30 s apart) until it exists, since a durable made after the
#       backfill publishes starts past its answers; ci-lane activate at the next generation, id
#       loadtest-<run>-<step>-activate, with the evidence record the docs say to gather, read from
#       Service listener's EndpointSlices and each replica's start line (ENVOY_GITHUB_CI_COPIES=on),
#       refused before activation where a replica does not copy or terminates; a wait until the
#       database's clock is 10 minutes past the activation, the full
#       ci-backfill (--steady-hour <owner>=0 for each owner of the copy's open and merged heads, its
#       reads answered by the GitHub fake, run in the background and read every 30 s for up to
#       24 hours, its log <step>/ci-backfill.log; the fake first stamps every head's check suites,
#       check runs and workflow runs as made then (POST /_githubfake/ci-made) and answers a core
#       rate limit of CI_BACKFILL_FAKE_CORE, 250000, from before the backfill to its end (PUT and
#       DELETE /_githubfake/limits, the latter back to production's 15000, also where the backfill
#       fails), and that one command runs with DISPATCH_TEST_HOOKS=1 and
#       DISPATCH_TEST_CI_BACKFILL_SPACING of CI_BACKFILL_SPACING, 50ms, so each installation's calls
#       go 50 ms apart in place of production's 1 s: a ten-times copy's ~50,000 heads of ~4 calls
#       each take ~2.8 h, not ~55 h, and 72,000 calls an hour stay under the backfill's 40% share of
#       250000 even with the copy's loops spending production's whole 15000 beside it; its time
#       counts in run.ready_to_start_hours); the listener rolled to ENVOY_CI_VERIFY=off, as a
#       serving listener runs (the listener's suite-completeness guard and its listener-ci-repairs
#       reader are its build's own, and run wherever it takes GitHub's webhooks); listener-ci-repairs
#       read, as often, until it holds no pending or unacknowledged answer, so the listener has
#       folded the backfill's answers (the docs' recovery step 5); then ci-lane serve
#       --generation N. The backfill runs in the Dispatch pod where the measured build's
#       ci_backfill_pace.go reads DISPATCH_TEST_CI_BACKFILL_SPACING; where it does not (a main
#       commit from before the hook), the switch is refused before anything is made unless
#       --ci-backfill-commit names a backfill commit, main plus the hook, whose envoy-dispatch then
#       runs the backfill in a pod of its own, ci-backfill, made from the Dispatch pod's settings
#       with that commit's own image by digest, envoy:<commit>, else the candidate
#       envoy:test-<commit> (An image for a commit, below; a commit with neither is refused before
#       load, naming its image tags; --ci-backfill-image in-cluster),
#       and deleted after it. The run checks in the checkout's git store that the measured build is
#       the main commit the checkout's head last merged: of the two parents of the last merge on the
#       head's first-parent line, the one refs/remotes/origin/main holds, refused, naming why, where
#       the head holds no merge, the merge has more parents, or the ref holds neither parent (a ref
#       older than that main) or both. It checks that the backfill commit's one parent is that
#       commit and its diff from it holds only the hook's files (CI_BACKFILL_HOOK), each byte-equal
#       to the head's, and stops before load naming the file otherwise; in-cluster, which has no git
#       and no registry, run-job makes that check, refuses a --ci-backfill-image other than the
#       commit's image, and --ci-backfill-check carries its record, which the run takes only whole,
#       as run-job writes it, and made at the head that is its own cluster.sh's commit,
#       LOADTEST_CLUSTER_COMMIT, which the loadtest image sets from its build's LEGION_COMMIT; an
#       image that sets none, or another head, is refused before anything is made, naming both. A
#       copy that serves the lane as restored takes the same check before its switch. A switch that
#       fails puts the listener's ENVOY_GITHUB_CI_COPIES and ENVOY_CI_VERIFY back as they were
#       before it, and leaves the copy's latest control a load test's that does not serve, which a
#       later step refuses before load unless --ci-lane serve switches the lane again. It goes on
#       only where ci_lane_serving then reads true and ci_check_runs holds a row; a command that
#       fails, or another read, stops the run before load, naming the step. As the window would
#       open, a lane in another mode than the setup left it, or that serves with no ci_check_runs
#       row, stops the run before load.
#   cluster.sh replay-prepare --namespace NS [--manifest FILE] [--from-dir DIR]
#       INFRA-639's LINUX replay inputs (default manifest from loadgen replay-input manifest) into the
#       template database dispatch_replay. Refuses, before it touches the copy, a manifest whose
#       seed is null (INFRA-639's seed is not uploaded yet) or whose seed check failed (check.passed
#       not true, version_size_mismatches or anchors_outside_logged_block not 0), an unset
#       LOADTEST_REPLAY_ISSUE, which names the issue the parts are file artifacts of (the manifest
#       names none), even with --from-dir, and a run of --layout split. Then downloads
#       (or copies from --from-dir) and verifies the parts with stack.sh replay-get's code
#       (common.sh replay_get_bundle, replay_fetch_parts) under <run>/replay/; streams the dump into
#       the Postgres pod and restores it (pg_restore --no-owner --no-privileges) into a fresh
#       database dispatch; prepares the checksum-matched immutable fixture's project creator,
#       recording the changed-event count; starts both listeners, then Dispatch, which migrates it
#       (one fail-fast migrate Job for an image that carries envoy-dispatch migrate); waits for /healthz
#       (its schema_version), the block-index backfill, without the documents that the seed can
#       never index (common.sh replay_block_index_skip), the search upkeep's first count (loadgen
#       seed-finish -only search_upkeep), and the quiet check (Dispatch below 0.05
#       cores over 30 s in the sampler's cgroup reads); stops both, runs vacuum analyze and
#       loadgen replay-checksum, and renames the database to dispatch_replay. Writes
#       <run>/replay-prepared.json, whose block_index_excluded names those documents, and keeps the
#       manifest as <run>/replay-manifest.json. A template of the same seed dump is reused.
#   cluster.sh replay --namespace NS NAME [--from 0] [--to 39m] [--typing [--typing-peers 2]
#                     [--typing-rate 5] [--typing-docs 20]] [--open-docs M]
#       Refused on a run of several Dispatch servers. The reset from dispatch_replay (refused
#       without it), the bundle into the runner, then loadgen run -allow-foreign -source replay at
#       rate 1 over the sub-window, then the step's after-work and loadgen codepaths beside the
#       outage (historical replay readings:
#       dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md).
#       The residual <run>/replay-residual.md combines replay-residual.md's lines with the seed
#       check's anchors by placement rule and sign-flipped versions from <run>/replay-manifest.json.
#       --typing adds browser typing, and --open-docs M the open-documents drive beside the replay
#       (both below).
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
#       is not judged. Refused under --layout split, whose worker pods serve no document.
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
#       end inside the drive's measured window. --markers, --nats-down and --count-notifications read
#       the Postgres pod, so a run whose database is in Cloud SQL refuses them.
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
#   cluster.sh status --namespace NS          the lock, the run, listener's size and ComputeClass, the
#       run's hold, its daemons and its pods.
#   cluster.sh down --namespace NS [--run ID] deletes everything labelled with the run id and the
#       lock, removes the run's hold, and waits until nothing of the run is left. Before it deletes
#       anything it records each pod of the run the cluster disturbed (disturbed-pods.json, below)
#       into the run's last replay-mix step where that step wrote none, having stopped before its
#       end, else into the run's directory, and says each in its log; so does every teardown of all
#       and tenfold, the one after a failure too. A lock of
#       another run is deleted only when --run names that run. A run another PID namespace
#       started keeps its daemons: down says so, and they stop on their own (below).
#   cluster.sh end-run --namespace NS --job JOB --at TIME [--run ID] [--discard-copy]   waits until
#       TIME (RFC 3339) and then deletes, as down does, what is left of the run that the run-job Job
#       JOB made with --own-names, or, with --run, of the run ID that JOB holds, which a run made
#       without --own-names needs, since its parts do not carry JOB's name. No deadline ends a run's Dispatch, listener, hub and stand-ins: only the run's
#       own end does, so a run whose Job is lost keeps them up. Start it with the run, as a Job of
#       its own (run-job --retries): TIME is fixed, so a pod that takes over after an eviction ends
#       the run at the same time. Set TIME past JOB's own deadline and its 600 s of clean-up: a JOB
#       that still runs at TIME is deleted first. It finds the run by the fixed names of its lock,
#       runner, Postgres, hub, their claims, listener and Dispatch, and deletes nothing of another run, no
#       recall evidence and no campaign record. It fails, naming them, where parts named as JOB's
#       carry no run label. It ends before TIME, deleting nothing, once JOB has ended and nothing
#       of its run is left; a JOB that it never saw may still start, so for that it waits. It
#       deletes nothing, and fails, where down would keep the finished copy (--discard-copy deletes it
#       all the same) or where the lock names a holder that is no pod of JOB, as after a take-over:
#       give the Job that took the run over an end-run of its own. A run made with --own-names is taken
#       over by a Job of the same name, which the first Job's end-run cannot tell from the first: delete
#       that end-run with the first Job. ID is in JOB's log once up has begun.
#       The scratch instance has its own end, --delete-after.
#   cluster.sh hold --namespace NS [--for DURATION]   holds the run that is up for DURATION
#       (default 2h), starting its daemons again when they stopped: while the hold lasts its
#       heartbeat renews the lock with no command of the run running, so no other worker's up
#       calls it stale. Refused when no run is up.
#   cluster.sh all --namespace NS <up's flags except --dispatch-image, the layout flags, --github-fake,
#                  --github-fake-image, --github-fake-graphql-costs, --bus-allow-batched, --outbox-lane-window, --unindexed-documents,
#                  --merge-window-sample, --merge-window-no-record, --mix and --db-empty> --profile quick|full [--manifest FILE]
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
#   cluster.sh start --namespace NS --reuse-copy copy.json --private-projects none --public-projects FILE
#                    [--unindexed-documents N]
#       Brings a finished copy's Dispatch up again without copying: it guards the target (the
#       copy's own guard), checks that copy.json's copy-id is a complete copy in the run's
#       database's public.loadtest_copy_progress (loadgen copy -check-complete, which refuses a
#       foreign or unfinished copy-id, a copy that other privacy rules or other private
#       projects than --private-projects scrubbed, and one with a project that is not in
#       --public-projects FILE, as copy does), stages the validated record at /work/copy/copy.json for
#       replay, and only then starts both listeners as copy does and scales Dispatch up (one
#       replica). A missing list, a refused check or a failed transfer ends it with exit 1 and
#       scales nothing. Once Dispatch serves, it runs loadgen seed-finish as copy does, so a copy
#       whose first run stopped before seed-finish has every fill seed-finish waits for done before
#       replay-mix: the search items fill among them, until which Dispatch refuses every search
#       (503 SEARCH_ITEMS_NOT_FILLED).
#   cluster.sh tenfold --namespace NS <up's flags except the checker and browser-typing flags>
#                  ((--dump-bucket BUCKET | --dump-claim CLAIM) --dump-prefix dumps/<snapshot>/ [restore's flags]
#                    [--snapshot | --snapshot-class CLASS] [--hold-before-window] [--take-over RUN] | --from-snapshot NAME
#                      [--copy-record copy.json] [--hold-meaning-fill]
#                   --private-projects none --public-projects FILE [copy's --multiple, --baseline-*, --title-check-accept,
#                      --index-allowance, --migrate-image]
#                   | --seed [--seed-multiple 1] [--seed-image REF@sha256:DIGEST]
#                   | --database cloudsql ... (--recovery-point RFC3339 --build-start RFC3339
#                     --private-projects none --public-projects FILE [copy's flags]
#                     | --reuse-copy copy.json --private-projects none --public-projects FILE
#                       [--hold-before-window]
#                     | --dump-bucket BUCKET --dump-prefix dumps/<snapshot>/ [restore's flags]
#                     --private-projects none --public-projects FILE [copy's flags]))
#                  --mix FILE --rate-multiple R --session-multiple S --mix-hour day|peak|HH
#                  [--registered-session-multiple G] [--share S] [--plan FILE]
#                  --duration D [--warmup D] [--probe both|one] [--hot-set-relations FILE] [--mix-change C]... [--name tenfold]
#                  [--create-project KEY] [--report-note TEXT]... [--tree-fill-wait D] [--goroutine-interval D]
#                  [--production-peak FILE]
#                  [--db-reading NAME:EDGES:LIMIT=FILE]... [--pod-clocks on|off]
#                  [--schedule FILE [--schedule-start-minute N]]
#                  [--merges-per-day N [--merge-views N]] --embed-sample FILE | --embed-no-record WHY --stub-embed-latency D
#                  [--embed-query-delays FILE] [--production-answers FILE] [--production-tables FILE] --stub-embed-documents-latency D
#                  [--webhook-rates FILE [--webhook-hour HOUR|peak] [--webhook-rate-multiple N] | --webhook-no-record WHY]
#                  [--background-multiple M --phase-duration T --embed-pending N [--phase-mix FILE]
#                   [--background-base FILE --phase-pending P]]
#                  [--ci-lane serve [--ci-backfill-commit SHA [--ci-backfill-image REF@sha256 --ci-backfill-check FILE]]]
#                  [replay-mix fault, rollout, fleet or rollback flags]
#       The ten-times run as one Job: up, restore (on the copy's Postgres pod, the default, or, with
#       the dump's flags, into a database outside the pod that holds none yet, which up opens
#       nothing on, as with --db-empty), copy (or start --reuse-copy, on a database outside the pod),
#       replay-mix and down, in one process. The schedule and its checks are replay-mix's: only
#       the measured run is shaped, from minute N (default 0), with no window past the source
#       hour and no change to the pre-window. Its loadgen checks are made before up takes the
#       lock, with the loadgen up builds: replay-plan -source mix on --reuse-copy's copy.json, or
#       without it schedule-check, which refuses a day's capture at --mix-hour peak beside a
#       --schedule (give the schedule's hour) and leaves --plan to the check on the new
#       copy's record. Each hub claim holds this run's writes, sized from
#       --phase-duration, --duration and the two multiples before up makes it (The hub's data
#       volumes, below); up holds the hub's claims and the Postgres claim
#       together to the namespace's ResourceQuotas (up, above). On the pod,
#       the claim defaults to the copy of
#       production's 642.6 GiB at multiple 7 with 30% free (--source-size-gib 642.6
#       --claim-multiple 7, about 6426Gi; --pg-volume or either flag overrides it), and the
#       --baseline-* counts default to the read of production's (documents 130089, comments
#       268870, asks 13293, created on or before 2026-12-01), so without --multiple the copy
#       chooses the smallest multiple that reaches every floor. The restore refuses a dump more
#       than 24 hours before its own start, the start of the copy's build. tenfold makes the copy's
#       probe projects private before a window with --probe and public before any other. copy.json, which
#       --reuse-copy carries, records that start and the time the copy was ready, and loadgen judge
#       reports the hours from the snapshot to the build and from the ready time to the replay's
#       start, and holds neither to a limit. The copy census uses the
#       mix's source.from / source.to for write targets, or the last full UTC day before the snapshot
#       when that day ends after it. It leaves the judge's input, the run's mix,
#       copy.json and db-cpu.json in the Job's log and runs no judge: loadgen judge
#       -floors tenfold, in the issue pod, reads that log and gives the verdict. Any exit after up
#       runs down.
#       A run on production's data (without --seed) requires --github-fake before anything is created.
#       Each outside service production calls, including GitHub, uses a stand-in in the copy.
#       --merges-per-day is optional for production's data. --seed requires both --github-fake and --merges-per-day.
#       --seed is the source that copies nothing of production: in place of the restore, the
#       harness's seed in the copy's Postgres pod (what cluster.sh seed does: loadgen seed, seed-refs
#       and seed-finish in the runner, the template database dispatch_seed), then database dispatch
#       made again from it with the head's build serving it, then copy at --seed-multiple (default
#       1) with -private-projects none, recording the seed's end (seed.meta.json) as its
#       snapshot and its build's start, so the run gives no time of its own; its write targets are
#       the seed's own events before that time, since the seed wrote none on the mix's day.
#       --seed-image names an older
#       build by digest that up starts in place of the head's: it makes the seed, and the head's
#       build (--dispatch-image, or --dispatch-commit's image) is then applied in its place and
#       started on the seed, its migrate step first, so that step runs on a database the older
#       build's migrations made. Each build gets the settings that its own probe lists (up's help).
#       --seed refuses the dump's flags, --database cloudsql, --reuse-copy, and copy's --multiple,
#       --baseline-*, --private-projects, --accept-private-projects, --recovery-point and --build-start, by name, a
#       --background-multiple above --seed-multiple (the phase writes each item to that many
#       replicas), and a run with no --github-fake or no --merges-per-day, whose copy would hold no
#       GitHub App or no delivery settings for the attribution pass its replay stages (replay-mix's
#       help), before anything is created; the claim is up's --pg-volume (default 100Gi).
#       Every sample, --webhook-rates and --embed-sample is held to --mix's named day before anything
#       is created (up's help, the named day). --background-multiple is held to the copy's multiple
#       before anything is created where the run gives it (--multiple, --seed-multiple) or reads it
#       from --reuse-copy's copy.json, and, where the copy chooses it, once it has chosen, before any
#       step of the replay. A run on production's data, or with a pre-window phase, requires
#       --webhook-rates or --webhook-no-record (replay-mix's help). tenfold --seed with no phase,
#       a reduced run, may leave both out.
#       A run on a dump has steps, each a process of its own whose start, end and tries state.json
#       keeps (steps): load, copy, bus (--take-over, below), snapshot (with --snapshot), start, window. A load that
#       fails takes the run down. Where a later step fails, tenfold prints HOLD, keeps the copy, its
#       pods and the lock, tries nothing by itself and waits for cluster.sh next. The hold takes the run
#       down 20 minutes before the Job's deadline, or, once a snapshot of the copy is ready, after an
#       hour without a command. --hold-before-window holds the finished copy in the same way before its
#       window. A tenfold that ends while it holds a copy (its Job deleted, or next -- release) leaves
#       the copy and the lock; the run's state.json is kept in the Secret loadtest-run-state, and
#       tenfold --take-over RUN with the same flags, in a new Job, takes the lock from a holder whose pod
#       has ended, gives the runner Job its own deadline and goes on at the first step that did not end.
#       Where the run's Postgres pod writes its log to its container's output, and nothing of the
#       copy is written yet, the take-over first stops that pod cleanly, with no other session
#       connected, and starts this image's Postgres on the same claim.
#       A take-over of a finished copy, --from-snapshot and each step that starts Dispatch on one hold
#       it to this call's --private-projects and to this image's privacy rules before a server starts
#       or stops; a refused take-over ends with exit 1 and leaves the copy and the lock.
#       It refuses another --dispatch-commit; its image's loadgen and its --github-fake-image take the
#       place of the first Job's. If --nats-image, --nats-volume, --listener-image or a size of the
#       listeners (up's --listener-cpu, --listener-memory and --dispatch-listener-* flags, or their
#       defaults) differs from state.json, or a given --listener-compute-class does, or the run has one
#       listener, a bus step follows copy and precedes the hold. Without --listener-compute-class the
#       run keeps its class, and none takes it away.
#       Before any removal it checks quota with the old hub claims freed, then stops Dispatch,
#       listeners and the unfinished window's clients. A changed hub image or size replaces the
#       StatefulSet and claims through up's apply; matching values keep the hub.
#       The step applies both listeners and Dispatch's listener URL, then start brings them up.
#       A completed bus step is skipped when the next take-over's flags match the record.
#       With --database cloudsql, --hold-before-window needs --reuse-copy and holds the run on the
#       finished copy in the instance. Its steps are copy, which checks that copy as start --reuse-copy
#       does and restores nothing, start and window. A copy that the check refuses takes the run down;
#       where a later step fails, the run is held. The hold ends an hour after the last command, or 20
#       minutes before the Job's deadline where that comes first. Each end of the run, next -- release
#       and a deleted Job included, takes it down and leaves the instance and the copy in it, so
#       --take-over is refused. What a window writes stays in the copy: the log and the report of a
#       window name the run's windows before it.
#       --snapshot takes a snapshot of the finished copy's disk before its window, of the
#       VolumeSnapshotClass dispatch-scratch-copy or of --snapshot-class CLASS, one whose deletionPolicy
#       is Delete: copy.json, copy-steps.json, the census, the rankings and each stage's span are kept
#       beside the database, and no log, since one can quote the source's data; so a run from the
#       snapshot reports the copy's slow statements as unmeasured. Dispatch and Postgres stop, and the
#       window waits until the snapshot is ready. The step first reads that the Role
#       dispatch-scratch-sql lets the namespace's sweep delete old snapshots, and fails where it does not,
#       unless --snapshot-ends TIME --snapshot-ends-reason TEXT gives the snapshot an end of its own,
#       the time at which that sweep deletes it. down
#       never deletes a snapshot. tenfold --from-snapshot NAME, in place of the dump's flags, makes the
#       Postgres claim from it and goes on at the step start, whose migrate step runs again and reads a
#       disk that no cache holds yet, so copy's --migrate-image is of use there too; it refuses a
#       namespace that still holds another copy's claim. The run reads the copy's records from that
#       disk and ends, naming the file, where it holds none. --copy-record FILE takes the copy's
#       copy.json in their place, for a snapshot made without cluster.sh snapshot; the snapshot
#       still needs the label dispatch-loadtest/copy. FILE is held to --public-projects, --schedule,
#       --plan and --background-multiple before anything is created. Where the database names no
#       build before migration 20261125163550, up adds one such row to server_build_announcements,
#       since a server that finds none reads every event. Where the copy's record names no probe
#       projects, the step start writes them before seed-finish. --hold-meaning-fill pauses the fill of
#       meaning_vectors where it is not done, and each window's report says so; it is refused on a copy
#       that its own image migrated, whose seed-finish waits for that fill.
#       A record with no ready_at, --reuse-copy's too, needs --tree-fill-wait, and is refused
#       without it before a server starts: that wait's default counts from ready_at.
#   cluster.sh next --namespace NS -- repeat | go-on | release | down [--discard-copy] | window NAME [replay-mix flags]
#                   | copy ... | snapshot ... | start ... | replay-mix ...
#       Gives a held tenfold, in its own pod, its next command: repeat runs the failed step again,
#       go-on passes over it (or ends --hold-before-window), window NAME runs a window of the run's own
#       flags with the given ones in their place, and under --layout split also --api-replicas and
#       --worker-replicas for that window alone (with --hold-before-window the hub's claim counts the
#       run's --duration twice, for these windows), release ends the Job and leaves the run, down removes
#       it. With --worker-replicas 0 the worker goes to 0 once the window's checks have passed, before its
#       load: no event leaves Dispatch for the bus, the outbox is not read, the run's pre-window phase is
#       left out, --kill-at, --rollout-at and a seed's copy are refused, and the report says that no worker
#       ran. The next window has the run's workers again.
#       Any other command is that command of cluster.sh on the run, with its own flags: start, copy and
#       snapshot need --private-projects and --public-projects there too. The Job's log holds its
#       output, and no list of private projects. A held run on a Cloud SQL instance takes neither copy
#       nor snapshot, since it does not stop, copy or snapshot the instance, and release takes it down.
#       A window after the 24 hours of the run's
#       --public-projects FILE takes a newer one, window NAME --public-projects FILE, copied into the
#       Job's pod first.
#       Repeated --mix-change values replace the run's changes for that window, in the given order.
#       The steps after the judged hour, in a run held with --hold-before-window: give the judged hour
#       first, window FIRST with no other flag, then for the week's hour in which the agents write most,
#       and again for the one in which they search most,
#         next --namespace NS -- window SECOND --mix FILE --rate-multiple M --session-multiple M
#           --mix-hour peak --warmup 5m --duration 20m
#           [--webhook-rates FILE [--webhook-hour HOUR|peak] [--webhook-rate-multiple N]]
#       M is agents.multiple of the hour's own mix (loadgen mix-agents). Such a window leaves out the
#       run's --schedule, its --plan and its phase before the window (--background-multiple and its
#       flags), and runs on the same copy with no restore, no copy and no vacuum. The run's --webhook-rates (or
#       --webhook-no-record) are of the judged hour's day, so give those of the mix's day where it is
#       another one: they take the place of the run's. The run's --webhook-hour and
#       --webhook-rate-multiple stay in force unless the window gives its own, or gives
#       --webhook-no-record. The Job's Secret
#       holds the first command's files alone: put the step's into the Job's pod with kubectl cp and
#       name their paths there. Each window writes steps/NAME and its own files to the Job's log, so a
#       step that fails leaves the judged hour's as they are, and the hold goes on; loadgen judge reads
#       one window by -from and -to, the times of the two HOLD lines around it. End the run with down
#       --discard-copy, or on a Cloud SQL instance with down alone, which leaves the copy: go-on would
#       run the judged hour once more.
#   cluster.sh snapshot --namespace NS --private-projects none --public-projects FILE [--snapshot-class CLASS] [--name NAME]
#                       [--snapshot-ends TIME --snapshot-ends-reason TEXT] | --delete NAME
#       Takes the snapshot of the run's finished copy, as tenfold's step does, under NAME (default
#       copy-<run>), once the copy is held to the list and to this build's privacy rules as start
#       --reuse-copy holds it, or deletes one that cluster.sh took. It refuses a run on a Cloud SQL
#       instance.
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
#                  --private-projects none --public-projects FILE (but with --seed-manifest) [copy's --multiple, --baseline-*,
#                  --title-check-accept]
#                  [--before-multiply-sql FILE]... [--neighbour-profile FILE --neighbour-schema FILE]
#                  (--production-flags FILE [--flag-differs NAME=REASON]... | --production-flags-no-record WHY)
#                  [--m1-life D] [--graph-build-timeout D] [--dispatch-env NAME=VALUE]... <up's flags but the database's>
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
#       sha256 of SHOW ALL's name=setting lines in byte order, their count, track_io_timing, each
#       flag that the tool answers for the instance beside the database's own setting (flags: name,
#       flag, setting, null where pg_settings does not list it) and each
#       extension's name and version), where a flag that the database does not run with stops prepare,
#       and so does a track_io_timing off, naming it, as
#       the statements' read times are zero without it (before up, the instance's track_io_timing
#       flag as the tool's create answers it, and where that is not on the tool's set of --flag
#       track_io_timing=on, which keeps its other flags, with its answer read again: a flag still not
#       on stops prepare, naming it; prepare.json's track_io_flag {read, set, after}); the meaning_vectors fill on dispatch by
#       dispatch-fill, a Dispatch with no NATS,
#       until public.meaning_vectors_fill is done, read in the SQL pod every 30 s for at most
#       --graph-build-timeout (default 20h, the most a fill or a meaning-graph build at ten times may
#       take; it is also each seed-finish's -timeout below, its job bounded by it and 30 min more),
#       then, read every 30 s for at most --graph-build-timeout more, until no search index build
#       runs on dispatch: no session holds the build's advisory lock (store.SearchIndexLockKey), no
#       index of search_items builds (pg_stat_progress_create_index), and dispatch-fill's log
#       (logs/dispatch-fill.log) holds no line that starts its background build ('... in the
#       background') without the line that ends it after it ('dispatch: built the search indexes in
#       the background ...' or 'dispatch: another process built the search indexes ...'), since a
#       build left running keeps a session on dispatch, whose copy as a template the ranking needs;
#       or until the first reading whose log holds the build's third failure line ('dispatch: the
#       background build of the search indexes failed ...', each of which prepare posts; the server
#       tries again a minute after each, so a failure followed by an end line is a build that ended)
#       after its last end line while no build runs on dispatch. An image-migrated dump refuses
#       that third failure; the immutable seed records it and continues. prepare.json's search_index_build records
#       the line that decided it, or none, with a null line, where dispatch-fill logged no
#       background build, and failures, each failure line in order; a build still
#       running at that bound stops prepare, naming it, before anything past the
#       fill. Then, read every 30 s for at most --graph-build-timeout more, until each index that a
#       release declared in public.index_build_declarations is built (a server without the table has
#       none to wait for), since a server that is stopped leaves its build running and the multiply
#       keeps only the indexes it finds; an index not built by then stops prepare, naming it. A
#       migrated dump's paused fill is resumed once with its recorded backup reference,
#       at multiple 1 and again at the chosen multiple if paused; state.json and prepare.json
#       record those resumes. A paused seed fill still refuses. Then dispatch-fill is stopped and
#       deleted (fill). Before the multiply, loadgen copy-fills -before-multiply counts the rows of
#       search_items by kind, the live items that ought to have one and those still queued
#       (prepare.json's search_items_before_multiply, which says so where the server is older than
#       the table). Counts that differ stop nothing, since the copy's search_items is written anew;
#       prepare stops only where search_items holds a kind that the copy does not fill. Then
#       every meaning graph its pass built, each HNSW index
#       on a partition of meaning_vectors, is dropped, the list, its query and each
#       drop in prepare.json's meaning_graphs_dropped (drop-meaning-graphs); the tool's clone of the
#       instance, PART-m1, whose --m1-life defaults to 12h and may be given in whole minutes or hours
#       from 30m, never later than this copy's --delete-after (clone-m1; prepare.json's
#       m1_delete_after): a graph build of it that still runs 5 minutes before that time stops
#       prepare, naming it. Then two sides at once, of which a failure of either stops prepare
#       and deletes the clone: on the clone, behind its guard, dispatch-m1, a Dispatch with no NATS,
#       and loadgen seed-finish -only meaning_vectors, which waits for the graphs built at multiple
#       1, then dispatch-m1 deleted (graph-build-1x), loadgen hnsw-count -multiple 1 on the clone
#       into hnsw-m1.json, of each HNSW index of embeddings and of meaning_vectors' partitions
#       (hnsw-m1), and the clone deleted (delete-m1); and on the instance, copy at --multiple or the
#       floors' multiple (copy, and its steps: ranking, the source's; multiply; probe, the probe
#       projects), whose ranking of the copy runs with -defer-ready, as the copy's build goes on past
#       it, and whose seed-finish waits for the fills after the multiply and for the graphs
#       built at the multiple (fills-after-multiply), and its parts, each from the copy's Dispatch's
#       start to seed-finish's settled read: graph-build-sized (meaning_vectors) and word-counts
#       (the term statistics totals). In image mode search-items-rebuild times copy-fills between
#       multiply and server boot; the seed keeps its search_items_fill wait. On both, the copy's Dispatch
#       has also read each meaning graph since PostgreSQL's start before its ranking begins, as a
#       recall check of the copy asks. Once both are done, loadgen hnsw-count at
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
#       nothing through the copy's listener. The instance's databases, pg_database's names,
#       dispatch's search_items_search as pg_get_indexdef writes it, and whether
#       search_items_search_next and search_items_search_old, the indexes a swap of definitions
#       leaves, exist (to_regclass), read in the SQL pod (databases; prepare.json's
#       databases_before_neighbours, search_items_search, null where dispatch holds no such index,
#       and search_items_search_next and search_items_search_old, true where left, which prepare
#       also prints). With
#       --neighbour-profile FILE (loadgen neighbour-profile's) and --neighbour-schema FILE (loadgen
#       neighbour-schema's; each needs the other), loadgen neighbour-seed -profile -schema then makes
#       the test-owned databases loadtest_neighbour_* the shared shape runs' neighbour load runs on,
#       from the runner on the instance's DSN (neighbour-seed). Then prepare refuses to freeze a copy
#       that holds a private project, naming it, or a limited member (loadgen copy -check-visibility
#       public), as every replay without --probe would refuse its clones, and one on which the search
#       upkeep's first count has not ended (common.sh upkeep_counted_check). Then VACUUM (FREEZE, ANALYZE) and
#       CHECKPOINT on dispatch in the SQL pod, which end the copy's build: its ready time is frozen_at,
#       the copy server's now() read once the checkpoint has ended, which loadgen copy -mark-ready
#       writes once into copy.json's ready_at (a ready_at already there stops prepare); loadgen
#       job-files of instance.json, copy.json, the
#       census and the rankings, hnsw-m1.json, hnsw-m10.json, prepare.json (the instance, whose name
#       is the prepared copy's; the dump's snapshot, as snapshot; each step's start and end;
#       frozen_at; the database's size,
#       the dropped graphs, the run's
#       --dispatch-env, the restore's start (build_started_at) and --graph-build-timeout, the starts
#       and the end of the search upkeep's first count (search_upkeep_count), and the records above) and
#       neighbour-seed.json to the Job's log; and down, which keeps the instance
#       until --delete-after, when the sweeper deletes it: shape and derive clone it before then, and
#       the campaign starts every shape run within 24 hours of the copy's ready time; the judge reports
#       the hours (run.ready_to_start_hours). Any failure after the create runs down and leaves the instance for a
#       person to read, naming it and its delete command. prepare refuses a --flag of
#       shared_buffers or effective_cache_size: every shape keeps Cloud SQL's default of each. Each
#       --dispatch-env and --production-env NAME=VALUE is up's (above): set on every Dispatch
#       Deployment the run starts, dispatch-rank among them, before it serves. derive takes none: it starts no Dispatch. The
#       instance's memory over each step is Cloud Monitoring's, which the issue pod reads over the
#       step's times: the Job has no Google identity.
#       --seed-manifest FILE (a schema 1 replay manifest, the named day's, whose seed the dry run
#       copies) restores the manifest's seed in place of a dump: --seed-issue KEY is the issue whose
#       file artifacts its parts are, and --seed-wait D (default 60m, below the restore's own
#       deadline) how long the restore waits for them; --dump-bucket, --dump-prefix and a sealed
#       dump's two flags are refused beside it, and so are a manifest with no seed, a failed seed check,
#       no seed.bytes, no seed.migration or a field that no replay manifest has, and a --multiple other than 1, which
#       it copies at (1 without it), each before the create. So is a seed that loadgen does not
#       know: loadgen replay-creator-sql must accept the seed's dump_sha256, the immutable fixture
#       of one project that it prepares. Two fields of the manifest's seed are optional.
#       creator_event_prepared true says that the dump holds that preparation, whatever its number
#       of projects; unindexed_documents N says how many of its documents no server can index (4
#       without it), which the waits for the block index leave out, here and in each shape run on
#       the copy. A manifest with either must say the same as the repository's manifest of that
#       dump_sha256, one of the replay-*.json files that loadgen carries (loadgen
#       replay-seed-named). The restore Job is the dump's, as the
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
#       to person-seed (a seed with creator_event_prepared true takes no statement), and the older
#       id map moved under the names loadgen reads; then the head's
#       migrate step and the copy as above. state.json's restore and prepare.json's seed ({manifest,
#       dump_sha256, issue, fixture_preparation}) name the seed; fixture_preparation is that record,
#       or {ran: false, seed_dump_sha256, creator_event_prepared: true}; prepare.json's snapshot is
#       the seed's.
#       --production-flags FILE is loadgen production-flags' reading of production's database flags, at
#       most 24 hours old when the command starts. With the settings, before any load, each of its
#       flags that the database runs without or with another value (16384 and 16GB are one value, and
#       so are on and true), and each flag of the instance that production does not have, stops
#       prepare, which names each with both values. --flag-differs NAME=REASON admits one flag's
#       difference; a flag named there that does not differ is refused. prepare.json's
#       settings.production_flags holds the reading and the admitted differences ({reading,
#       not_compared, differences: [{name, production, instance, reason}]}). A dry run that compares
#       none gives --production-flags-no-record WHY in its place (not_compared).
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
#                  --prod-address IP --shapes NAME[,NAME...] [--prepare-record prepare.json [--search-index-fix REF]]
#                  --public-projects FILE (but with a seed's --prepare-record)
#                  [--production-flags FILE [--flag-differs NAME=REASON]...]
#                  <up's flags but the database's>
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
#       to read, naming it and its delete command. Given --prepare-record, the prepare.json of the
#       copy it clones (the campaign gives every derive and shape it), it refuses,
#       before the tool runs, a copy whose record breaks the rule of the head's search index,
#       naming the copy and why: search_index_build failed, search_items_search not ending with
#       USING gin (project_key, kind, search) WITH (fastupdate=off), or search_items_search_next or
#       search_items_search_old left; given --search-index-fix REF too, INFRA-7302's fix that the
#       campaign's resume carries, it clones it all the same, saying so. Given --production-flags, the
#       clone is held to production's flags as prepare's instance is, before the VACUUM (derive.json's
#       settings, null without it).
#   cluster.sh shape --namespace NS --prepared NAME --instance-part PART --delete-after TIME [set's SHAPE flags]
#                  --instance-prefix P --tool-configmap NAME --tool-key KEY [--scratch-sql-image REF]
#                  --prod-address IP --reuse-copy copy.json --private-projects none --public-projects FILE
#                  [--prepare-record prepare.json [--search-index-fix REF]]
#                  (--production-flags FILE [--flag-differs NAME=REASON]... | --production-flags-no-record WHY)
#                  (--neighbour-profile FILE
#                  [--neighbour-conns N] [--neighbour-start-minute S] | --drop-neighbours)
#                  --wave N --run-kind first|second|control|control-delay|rerun|ladder
#                  [--keep-instance] [--base-build] [--dispatch-env NAME=VALUE]... [--graph-bound KIND>N|KIND>=N]... [--graph-kinds FILE]
#                  [--production-env NAME=VALUE]...
#                  [--prewarm-log-pattern TEXT] [--headroom F[,F...]] [--headroom-mix F=FILE]...
#                  [--connection-memory-split] [--headroom-duration D]
#                  [--prewarm STEP[,STEP...] --prewarm-duration D --prewarm-at OFFSET
#                   [--prewarm-past-60 ID [--prewarm-past-60-size D] --prewarm-scope-bytes N]
#                   [--prewarm-past-search-limit]]
#                  [--hub-claim-bytes N] [--pause-after-measured --pause-max D] [--after-hour-bound D]
#                  [--swap-index swap --swap-index-bytes N | --swap-index first-commands] [--start-by T]
#                  [--sql-proxy-image REF:<version>@sha256:DIGEST --sql-proxy-service-account SA --sql-proxy-admin-address IP
#                   [--sql-proxy-cpu 12] [--sql-proxy-memory 4Gi] [--driver-sql-proxy-cpu 16] [--driver-sql-proxy-memory 4Gi]]
#                  <up's flags but the database's> <replay-mix's flags, --warmup of 30m or more>
#       With --sql-proxy-image, Dispatch's servers and the neighbour load connect as production's do,
#       through Google's Cloud SQL Auth Proxy: a sidecar in production's form on 127.0.0.1:5432 in each
#       replay Dispatch pod (--sql-proxy-cpu, --sql-proxy-memory) and in the driving pod
#       (--driver-sql-proxy-cpu, --driver-sql-proxy-memory). Its tag names its version and its image
#       needs a shell, which the sampler reads its cgroup with (roles dispatch-sql-proxy and
#       runner-sql-proxy of cgroup.jsonl). The pods run as --sql-proxy-service-account, whose Google
#       identity comes from the metadata server, with no token mounted, and resolve
#       sqladmin.googleapis.com to --sql-proxy-admin-address. The connection name is made of the tool's
#       instance line (its privateNetwork's project, its zone's region and its name), and no flag
#       gives one. The driving pod asks for more CPUs than Autopilot's default class takes, so
#       --runner-compute-class is required beside it. Everything else connects directly: the target
#       guard, the migrate step, the SQL pod, the seed-finish, pg-statements, the graph waits, the
#       GitHub fake and server-network, but server-round-trip, which goes through the driver's proxy.
#       Each target guard also proves, before any load, that the driver's proxy reaches the server that
#       the direct address does (loadgen copy -proxy-address), and one that does not stops the run,
#       naming both. shape.json's sql_proxy gives the image, the connection name and the CPUs and memory
#       of the servers' and the driver's, or null, and run.json, which ships with the measured step,
#       holds the same. judge-input takes -sql-proxy, by which a proxy at 90% of its CPU limit or more
#       at p95, or one that no sample was read of, voids the run.
#       With --print-requests, shape makes nothing, calls no cluster and prints what a run of the same
#       flags asks at its most of each line of a ResourceQuota, one JSON object, added up from the
#       manifests that it renders (derive --print-requests, a derive's): the campaign holds each run to
#       it before the run's instance is made. It needs only the flags that size a pod or a claim or add
#       a Service, and refuses --fleet, whose servers it would leave out.
#       Before the tool runs, --prepare-record and --search-index-fix refuse or let through the clone
#       as derive's do (a derived copy's runs give its prepared copy's prepare.json).
#       One shape's run, as one Job: the tool's clone of the prepared (or derived) instance from
#       PART (its full name and login Secret from the tool's instance line, which every later verb
#       and up take) and, given SHAPE flags, its set to them, each verb's request and return times in
#       verbs.json; up --database cloudsql on the clone's address and its login Secret (the clone's
#       own, which the tool names), with --dispatch-env and each --production-env the build lists on
#       every Dispatch Deployment before it serves; with --probe, the clone's PROBEA and PROBEB made private, and without
#       it the clone held to no private project and no limited member, before any server starts
#       (replay-mix holds each of the shape's replays to the same); start --reuse-copy with the copy.json of the copy the run clones (a derived copy's runs,
#       its prepared copy's); dispatch's settings and
#       extensions, read in the SQL pod as prepare reads them (shape.json's settings), where a
#       track_io_timing off stops the run before its replay, naming it (before up, the clone's
#       track_io_timing flag as the tool's last answer gives it, set on through the tool where it is
#       not, as prepare does: shape.json's track_io_flag); replay-mix shape with every
#       replay-mix flag given (its arms, --fault-delay among them, --warmup, --hot-set-relations and
#       --embed-query-delays), which ships instance.json (the tool's last answer) with the step's
#       files; the headroom steps; the split of the sessions' memory; the prewarm steps; with the clone still there (with
#       --keep-instance too, before the campaign's delete), the time, the outcome and the cross-project
#       readings of each related_checks row created in the measured window (the measured step's
#       meta.json window_start to window_end), none of its words, issues or actors, read in a SQL pod as psql's one JSON document {"columns": [names in the table's order, from the
#       catalog], "rows": [[values in that order]]} into related-checks.json (none where the
#       measured step replayed nothing, and a failed read is said, not fatal); verbs.json, shape.json
#       (the run's --dispatch-env with each --production-env set, production_env, each --graph-bound, the neighbour load's connections, each graph
#       wait's start and end, the void or late step, each prewarm-rate exit, the prewarm gate's read,
#       the settings, the measured warm-up, and index_upkeep: where state.json's index_upkeep_in_build
#       holds, the build listing DISPATCH_INDEX_UPKEEP_TABLES, loadgen upkeep-lines' summary of every
#       step's Dispatch pod logs (final-metrics-, after- and swap-<pod>.log) with tables_set; else
#       {in_build: false, why}), run.json and related-checks.json to the Job's log; then, taken in the
#       runner once nothing else runs, the times of one fixed computation (loadgen server-speed) as
#       server-speed.json, the median and the p95 of 1,000 round trips of SELECT 1 on one open
#       connection (loadgen server-round-trip) as round-trip-after.json and the most bytes the
#       instance sends (loadgen server-network) as network-limit.json (none after a void or late
#       step; a failure is said, not fatal). The same round trip is read before the measured step's
#       load, once its graph wait has ended, and ships right after run-measured.json as
#       round-trip-before.json; both go through the Auth Proxy where the run has one;
#       down; and the tool's delete of the clone unless --keep-instance. Any exit after the clone
#       runs down and that delete (or, with --keep-instance, names the clone and its delete
#       command). The measured replay's warm-up at the ten-times rate is --warmup, which shape
#       refuses under 30 minutes.
#       Every shape's measured warm-up ends at the first minute after its minimum whose last
#       10 minutes' mean disk reads are under 5% of its highest minute since load began, and whose
#       mean CPU is within 5 percentage points of the preceding 10 minutes.
#       The campaign reads both Cloud Monitoring series and touches /work/steps/shape/warmup-done.
#       A minute without a reading waits; it is never zero.
#       Replay and neighbour drive use that same file, -warmup 7200s and -warmup-min <--warmup>.
#       At 2 hours their warm-up ends in any case and its record says not settled.
#       shape.json's warmup keeps the file, minimum, maximum and the replay's own end.
#       What follows the window follows the one loadgen run opened, as its meta.json gives it once
#       written: a timed arm of the measured replay at or past --warmup waits for the window and
#       fires that far past --warmup into it, and pg-statements and the neighbour load stop when the
#       run ends its window. --webhook-rates is refused because its planned duration cannot follow
#       a warm-up ended by a file. The hub's claims hold the 2-hour bound on every shape.
#       Before the
#       measured replay's warm-up and each headroom step's, once Dispatch serves, the Dispatch pods'
#       log lines holding --prewarm-log-pattern (default 'meaning vector', which the prewarm's lines
#       of each build hold, its pass's and its session reads'), each after "<pod>: ", stream into
#       the runner's /work/steps/<step>/prewarm-log.txt as they come (a step after the measured
#       one's is prewarm-log-<step>.txt, a prewarm step's <step> its id: one Job log holds every
#       step's files, and a name there is one file), while loadgen
#       graph-walkable -pg-file <the clone's DSN> -wait -interval 5s -stall-log that file
#       -stall-after 30m [-deadline T] -bound 'KIND>N'... -out /work/steps/<step>/graphs-warm.json -graph-kinds /work/steps/<step>/graph-kinds.json
#       (graphs-warm-<step>.json after the measured step, which also ships its judge-input.json,
#       meta.json and summary.json as judge-input-<step>.json, meta-<step>.json and
#       summary-<step>.json, and its fleet.json, images.json, layout.json, stand-ins.json,
#       hub-store.json, background-start.json, background-end.json, meaning-graphs.json,
#       bus-stream.json and attribution-passes.json, where
#       it has them, likewise as <name>-<step>.json) waits in the runner until the meaning graphs are walkable. Each -bound is a --graph-bound as
#       given, a kind's exact-read bound in the server's build (replay-mix's), and shape needs one at
#       least; graph-walkable refuses a catalog holding copies of a kind no bound names (exit 4,
#       below). T, given to the measured step's wait
#       alone, is --start-by where given, else the dump's snapshot (--reuse-copy's
#       source.snapshot_time) plus 24 hours, after which the measured replay does not start and the
#       run ends as late; a headroom step may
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
#       after the measured one, at --rate-multiple, --session-multiple and --merges-per-day times F
#       for --headroom-duration, with no timed arm of the measured replay. Where --mix is a load by agents
#       (loadgen mix-agents), which no multiple or share takes above itself, each factor needs
#       --headroom-mix F=FILE: the load of the same week and hour for F times --mix's -target, sent at
#       that file's own multiple. It holds no merges, so the step takes --merges-per-day times F here
#       too. Any other file is refused before the clone.
#       The measured step also records what one of Dispatch's database sessions takes of the instance's
#       memory, and only looks: loadgen connection-memory-states counts Dispatch's sessions by pool once,
#       as the drain starts, and connection-memory-states.json holds that count, the drain until the
#       servers' stop, and the time from their stop to the next read of the instance. It holds the run
#       for nothing, and a count that fails is said, not fatal. The file also holds the instance's
#       huge_pages_status, read once after the count, or why it was not read.
#       With --connection-memory-split (never on a second run or a control), one more replay, the step
#       memory, runs after the headroom steps and before the prewarm steps, at the measured replay's
#       multiples for --headroom-duration, which it needs, with no neighbour load. After its drain it
#       holds three states of three whole clock minutes each: the step's end, the shared pool's
#       sessions ended (pg_terminate_backend), and the servers stopped. It waits for no graph and has
#       no judge's input, so nothing in it voids the run or a later step. The one file it ships,
#       connection-memory-states-memory.json, holds each state's times and its sessions at both ends.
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
#       {NAME: VALUE}, less any that production_env records as not set, which the step leaves out and
#       the run's log names; a stop step is timed, as a restart is, from the first connection accepted
#       after the instance's start (accepting_at), and nothing restarts Dispatch or the instance
#       between its stop and that connection. A malformed step or setting, a NAME twice in a step
#       and a step twice (but the step --prewarm-past-60 names, below, which may repeat an earlier
#       one) are refused, naming
#       it. At --prewarm-at, counted from the start of the step's load, its warm-up included, and
#       refused unless it is at least 3 minutes past --warmup (the load's set-up takes about a minute
#       before the window opens, and a window beside a neighbour load waits for the next full minute)
#       and less than --warmup and --prewarm-duration together, the run calls the tool, restart for a
#       restart, and stop then start for stop, which
#       empties Enterprise Plus's data cache, recording the request and the tool's return; from the
#       request on the runner tries a fresh connection to dispatch once a second, and the first one
#       accepted after one refused is when the instance accepts connections again (restart_at,
#       accepting_at and restart_to_accepting_s in prewarm-arm-<step>.json and shape.json's
#       prewarm_steps, and prewarm-report's -accepting-at, at most 1800 s); after the tool's return the
#       runner tries a fresh connection to dispatch once a second until one is accepted (the ready
#       time, its source the first accepted connection, at most 1800 s); then, with the pods'
#       prewarm lines streaming into the step's prewarm-log.txt as above, loadgen graph-walkable
#       -wait -interval 5s -stall-log that file -stall-after 30m -timeout <the rest of the step's
#       window> -bound 'KIND>N'... -out graphs-warm-<step>.json -graph-kinds graph-kinds.json, a runner job, waits until the meaning
#       graphs are walkable again (its exit 1, not back by then, the log stalled or the step's yield,
#       is recorded, not fatal; exit 4 stops the run), and loadgen prewarm-rate reads the log;
#       prewarm-arm-<step>.json records the times and that exit. After the step, loadgen
#       prewarm-report -step <its directory> -name <step> -restart-at <request time> -ready-at <ready
#       time> -walkable graphs-warm-<step>.json -out prewarm-<step>.json in the runner, which
#       job-files ships with the arm's record and graphs-warm-<step>.json. Then the step's other
#       files go to the Job's log (loadgen job-files -tree) where their names are on the list of files
#       that may (step_files.go); files.json names each other one with its bytes, its sha256 and why it
#       stayed behind. A run that fails hands over the files that all its steps wrote the same way
#       before its teardown, at most 16 MiB and 120 s for the runner's and as much for the Job's own; a
#       handover that fails is said and stops nothing.
#       A replay running while Cloud SQL restarts meets failed requests: a prewarm step is never the
#       judged window.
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
#       "bytes_read": the prewarm log's read bytes as prewarm-rate reads them, "bytes_left":
#       --prewarm-scope-bytes less those (at least 0), "projected_end": for a cut, at plus bytes_left
#       at prewarm-rate's rate_bytes_per_s (null for prewarm_end or where it has no rate)}; where
#       prewarm-rate wrote no record, or one that cannot be read, the three are null and
#       bytes_missing says why. job-files ships the record with the step's files. The step's
#       prewarm-report takes -prewarm-rate prewarm-rate-<id>.json where prewarm-rate wrote one, and
#       shape.json's prewarm_steps gives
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
#       within it; shape.json records that p95 and the skip, and the headroom steps still run.
#       --prewarm-past-search-limit runs them all the same, for a dry run, which tries each step. A
#       shape is shared or alone, and shape takes exactly one of --neighbour-profile FILE (shared:
#       loadgen neighbour-drive in the runner, on the clone's DSN, -start-minute --neighbour-start-minute
#       (default 0, from 0 to 59) and -minutes the measured replay's --duration in whole minutes,
#       from 1 to 60, with their sum at most 60; -warmup the measured replay's warm-up and -duration
#       that warm-up, the window and 2 min; -conns --neighbour-conns (default 64, so 256 calls in
#       flight on each database), into neighbour.json, which job-files ships. Warm-up and the
#       post-window load use the hour's mean. It starts once the replay has made its lists, the
#       replay's load starts once its log says it drives, and it gets a SIGTERM at the window's end;
#       the headroom and prewarm steps run without it)
#       and --drop-neighbours (alone: each database
#       loadtest_neighbour_* of the clone dropped with (force) after start --reuse-copy's guard,
#       before the replay). With replay-mix's --schedule FILE and --schedule-start-minute M, the
#       measured step alone replays the schedule from minute M; the headroom, restart, prewarm and
#       past-60 steps run at the hour's mean rate (loadgen run -mean-rate), each checked with loadgen
#       replay-plan before the clone, and their records say so. A shared run's --neighbour-start-minute must be M,
#       refused before the clone otherwise, and shape.json's schedule gives {file, start_minute,
#       steps: the steps it ran in} (null without it). A second run, a control and a control-delay run (--run-kind second,
#       control, control-delay) take no --headroom and no --prewarm: they hold the warm-up, the
#       graph wait and the measured hour alone. control-delay is the head's run with a delay on the
#       search route, and needs --fault-delay. run.json in the shape step, which job-files ships with verbs.json and
#       shape.json, is the campaign command's read of the run for its late-run rule: dump_snapshot
#       (--reuse-copy's source.snapshot_time), copy (--prepared), wave (--wave, 1 or more), kind
#       (--run-kind) and replay_start, the measured replay's start or null where it replayed
#       nothing (void or late); its load names the files of --mix, --phase-mix and each --headroom-mix
#       with their SHA-256, and --share; job-files ships it also as run-measured.json right after the measured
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
#       and --prewarm, and --after-hour-bound. Its --reuse-copy may name no ready_at where it names
#       finished_at, from which the wait for the display tree fill then has its default bound; any other
#       run whose copy.json names no ready_at needs --tree-fill-wait.
#       --after-hour-bound D (a whole number of s, m or h above 0; the campaign gives it to each run
#       at the head's build, never --base-build) runs item 2 after the measured step's collection,
#       judging and the broker's restart: the measured step's pg-statements takes -queue-count-out,
#       so its count of search_items_queue each second (item 1) goes on past the window, through
#       the drain, the collection and item 2, into queue-count.json; loadgen after-hour counts
#       search_items_queue and search_term_queue before the head's servers start again with no
#       load (the stub embedder and the Legion daemons' stand-in, publishing nothing, up), then at
#       the first ready pod, then until search_items_queue drains and the first related-terms pass
#       that started after the first restarted pod started ends, for at most D from that pod's
#       readiness; each restarted pod's log goes to after-<pod>.log, apart from the measured
#       step's final-metrics logs. A restart with no ready pod within the start's own bound (READY_SECONDS)
#       loses item 2 with that cause, and the run goes on. The servers then stop again, so step 3
#       starts them as before, and job-files ships after-hour.json and queue-count.json. With
#       --pause-after-measured, the pause starts before item 2 and its D counts from that start, so
#       the recall check runs beside item 2. Item 4: every run at the head's build keeps from its
#       Dispatch pods' logs, for the counted hour, the drain and item 2's restart, the lines
#       INFRA-7302's checks read (loadgen kept-lines), and job-files ships kept-lines.jsonl.gz and
#       kept-lines.json, its count, size and each pod's coverage, before down.
#       --swap-index swap --swap-index-bytes N (the campaign's, on a first or second run of
#       n4-48-inrow at the head's build while the index swap under load is owed, never a control or
#       --base-build) runs the swap after the run's last step: every step before it leaves N bytes of
#       each hub claim free (the store watch stops, and cuts step 4, that much below its stop line), so
#       its step 4 never uses them. It writes /work/steps/swap-index/asked and waits up to
#       SWAP_ASK_SECONDS (1 hour) for the campaign's /work/steps/swap-index/answer: go, else skip and
#       why, which runs no swap. Then: the head's servers start again with no load (the stub embedder
#       and a holding Legion stand-in up), and it goes on only once each is ready and has logged no
#       build, a server not ready within the start's own bound (READY_SECONDS) or one that logs a build
#       ending it before its bound; main's gin (search) goes back as search_items_search from one SQL
#       file in the SQL pod behind the copy's guard (psql -v ON_ERROR_STOP=1, \timing on, its read
#       checked against main's definition, valid), its 2 hours counting from that file's start; the
#       replay at the measured step's rate with no schedule, --duration 100m --kill-at 5m --kill
#       dispatch-pod, the replacement's boot building the head's index under load. It ends at the
#       build's end line, at its first failure line (the server would try again a minute later and
#       start a second build), at its 2 hours, at its yield or fix-room file, at the store watch's cut
#       or at the replay's end; at any end it stops the replay first (its window-end file), then reads
#       pg_get_indexdef(search_items_search) and whether search_items_search_next or _old is left and
#       posts swap-index.json: the build's start, end or failure line, main's index's time back and its
#       psql times, the reads, the end and its cause, and for an end but the end line the build's lower
#       bound, from its start line to the stop. Each Dispatch pod's log from the servers' start goes to
#       swap-<pod>.log, but for each request line that carries no near_copy_step, in whose place comes
#       a line with the count of those left out, at least every ten seconds of them (after-<pod>.log
#       holds every line); item 4 keeps one more period, swap_index, its killed pod's stop planned.
#       --swap-index first-commands (the dry run's) runs the same ask, servers' start, main's index back
#       and reads with no replay. The instance is then deleted as for every run.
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
#                  --prod-address IP --neighbour-profile FILE --neighbour-schema FILE (--profile-wait D | --no-trial)
#                  [--warmup D] [--neighbour-conns N] [--flag NAME=VALUE]... [--keep-instance]
#                  [shape's --sql-proxy-* and --driver-sql-proxy-* flags]
#                  (--production-flags FILE [--flag-differs NAME=REASON]... | --production-flags-no-record WHY)
#                  <up's flags but the database's and --mix>
#       The neighbour load's calibration alone on a scratch instance of its own, as one Job (run-job),
#       each step timed in calibrate.json: the tool's create from PART at --tier, one of production's
#       series (db-custom-32-212992, db-custom-48-319488, db-custom-64-425984 or db-custom-96-638976:
#       32, 48, 64 or 96 vCPUs at 6,656 MiB each), Enterprise, zonal, on PD_SSD that holds the
#       profile's relation sizes with 30% free in whole GiB, with --flag track_io_timing=on (the flag
#       read from its answer, and set on through the tool where it is not, as prepare does) and each
#       --flag, held to the database's own settings and to production's flags as prepare's are, before
#       the seed (calibrate.json's flags and production_flags); up
#       --database cloudsql on it with --db-empty, which opens nothing there; the target guard on the
#       instance's postgres in the runner (loadgen copy -check-target -restore-create: the instance
#       holds no dispatch); create extension pg_stat_statements on postgres in the SQL pod, from
#       which loadgen neighbour-drive reads the server's statements; the neighbour databases made as
#       prepare makes them, by loadgen neighbour-seed on the instance's postgres DSN with
#       --neighbour-schema (loadgen neighbour-schema's) and --neighbour-profile (loadgen
#       neighbour-profile's); the trial, loadgen neighbour-drive in the runner on that DSN with the
#       profile, the whole load of the minutes that the profile's trial_window names (-start-minute
#       and -minutes), -warmup --warmup (default 30m), -full-minute, -duration that warm-up, the
#       minute the window may wait for, its minutes and 2 min, -conns --neighbour-conns (default
#       64), into neighbour-trial.json, which job-files ships at once with
#       instance.json and neighbour-seed.json; then a pause: the runner's
#       /work/steps/calibrate/paused holds one line, "calibrate <UTC time>", and every 10 s the run
#       looks for /work/steps/calibrate/profile.json, for at most --profile-wait D (a whole number of
#       s, m or h), which the issue pod copies in (kubectl cp to profile.json.part, then kubectl exec
#       mv to profile.json, so the run never reads half a file). A file there before the pause is
#       removed. A file that the run cannot take is named with why, and the run waits on for another
#       in what is left of --profile-wait. None that it can take by then stops the run. The
#       file is a profile, which holds the reads set for each minute, or a stop. The profile that the
#       trial ran, handed in again (the same sha256), starts the hour. Another one runs the trial
#       again: the last of its setting.trials, the trials its reads were set from, must name the
#       profile that this run's last trial ran (profile_sha256), and it must hold a database and a
#       trial_window; the trial runs on it over that trial_window, into
#       neighbour-trial-2.json (then -3, ...), which job-files ships at once, and the run pauses again,
#       each pause for at most --profile-wait. The run takes each file handed in out of the way, to
#       neighbour-profile-2.json (then -3, ...) beside it, so the next pause waits for a new
#       profile.json. A stop is {"stop": "<reason>", "setting": <a profile's setting>}, or a reason
#       alone, and ends the calibration there with no hour: the run prints the reason and, for each of
#       setting.databases, its reads_cost, reads_calls and cpu_of_target, records reason and setting in
#       calibrate.json's stop, ships it and exits 1. --no-trial runs no trial and no pause: the hour
#       starts after the seed, on --neighbour-profile. The hour is loadgen neighbour-drive on the last
#       trial's profile with the same warm-up and connections, -full-minute, -duration that warm-up, a
#       minute, the hour and 2 min, into neighbour.json, judged on its own minutes; loadgen
#       job-files of neighbour.json and calibrate.json (the instance's name, --tier, the relations' bytes and the
#       disk sized from them, the track_io_timing flag as the tool answered it, the warm-up, the last
#       trial's first minute, minutes and duration, the hour's duration, the connections, --profile-wait, the
#       sha256 of the profile each trial ran, in order, and of the hour's, null where no hour ran, stop, null but at a stop,
#       every figure of the trial and --profile-wait null with --no-trial, and
#       each step's start and end); down; and the tool's delete of the instance unless --keep-instance,
#       which names its delete command. Any exit after the create runs down and that delete. calibrate
#       takes no other SHAPE flag and no --dispatch-env: it starts no Dispatch. With --sql-proxy-image
#       the neighbour load goes through the proxy beside the driver, as a shape's does, and
#       calibrate.json records sql_proxy as shape.json does; the seed and the SQL pod stay direct.
#       In a run-job Job, prepare, derive, shape and calibrate each run up's own checks of their
#       flags before the tool's first create or clone, so flags up refuses make no instance.
#   cluster.sh failover --namespace NS --instance NAME --earlier-part PART --delete-after TIME
#                  --instance-prefix P --tool-configmap NAME --tool-key KEY [--scratch-sql-image REF]
#                  --prod-address IP --reuse-copy copy.json --private-projects none --public-projects FILE
#                  --harness-commit SHA --intake-merge SHA|none --intake-requirement TEXT
#                  --layout split --api-replicas 3 --worker-replicas 2
#                  --sql-proxy-image REF:<version>@sha256:DIGEST --sql-proxy-service-account SA --sql-proxy-admin-address IP
#                  [--make-regional] [--drop-neighbours] [--keep-earlier]
#                  [--failover-lead 3m] [--failover-wait 15m] [--failover-tail 2m]
#                  [--production-flags FILE [--flag-differs NAME=REASON]...]
#                  <up's flags but the database's> <replay-mix's flags>
#       A failover of the scratch Cloud SQL instance NAME, which holds the finished copy of copy.json,
#       under the replay of a saved mix; the README's "Failover run" gives the steps. It starts NAME, which
#       must be regional, or makes it so with --make-regional, for at most 3600 s; clones it as PART,
#       the control that holds none of the run's writes; runs up on NAME; and starts the replay with
#       loadgen failover, which writes down each write it sends, asks for the tool's failover
#       --failover-lead after the replay's warm-up, waits at most --failover-wait for the
#       operation's end and each web server's return, drives on for --failover-tail, ends the replay's
#       window and looks for the row of each write. --duration holds the three together or more. With
#       --schedule, whose 60 factors must have the mean 1, --duration is 60m and the replay is not ended:
#       it runs the whole hour, and a server or a database that fails again in it, or a minute outside
#       the failover that sent under 95% of its offer, makes the run not judged. The
#       servers and the replay connect through the Cloud SQL Auth Proxy, as in shape. NAME must hold
#       the database dispatch and the system's alone; --drop-neighbours drops the neighbour databases of a
#       shape first. The layout is --layout split --api-replicas 3 --worker-replicas 2. Given
#       --production-flags, NAME is held to production's flags before the load, as prepare's instance
#       is, and the run's output names each admitted difference.
#       steps/failover/failover holds the result (failover.md), its record (failover.json), what
#       the failover's command printed (failover.log), the tool's line of the operation
#       (operation.txt), both journals, the digests of the people that they name person-N (people.jsonl)
#       and the run's log; those that the run left also go to the Job's log, the last four gzipped. Then down, and the tool's delete of the clone unless
#       --keep-earlier, which loadgen failover-match needs to judge the journal again. NAME stays. Exit
#       status: 0 passed, 3 failed, 4 not judged, 1 no verdict or a pass of which a file did not
#       reach the Job's log. A signal, as at a Job's deadline, takes the run down with none of them
#       written there: the README says how long the deadline must be.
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
#       args, or CB_RECALL_<KIND>_L, _D, _ONE or _X of the env); outcome: pass, miss, invalid or
#       control_never_falls from the check's one verdict line
#       (V|pass, V|miss, V|invalid, V|no_proof; both kinds print the same lines, and no other line
#       decides it); setup_stop, on a --dry-run alone, for a check that exits 4 with one
#       STOPPED|not_ready|<what> line; and no_result, with
#       reason, for a Job cut at D, a non-zero exit (a counted check's setup stop among them, the
#       reason naming its line), no verdict line or more than one, an M line whose
#       head, main or multiple is not the HEAD_SHA, MAIN_SHA or COPY_MULTIPLE --check-env gives, a
#       K line at depths other than those passed, or a copy not ready within --ready-max ("not ready
#       after" that --ready-max, and no check run); verdict, m, readings (each K line by its fields'
#       names), controls (each D line), read_forms (each P line of a prepared check by its fields'
#       names, always empty for another check, whose P lines are not read), wrapper
#       (the E line), errors (psql's error lines), unparsed (a line of these forms that does not
#       parse), refused_input (the name of a REFUSED|input|<name> line, as printed, wherever it is
#       in the output, else null), not_ready (what the wait found missing, search_items_fill or
#       pass_index:<table>(<columns>), or a setup stop's <what>, else null), ready_at and
#       ready_waited_s (when the wait found the copy ready and how long it waited, else null),
#       post (the whole output after exit 0, else the E, P, LIMIT and error lines alone) and
#       output_tail (the log's last 200 lines). loadgen job-files frames recall.json and recall.log
#       into its own log under RUN (default LOADTEST_RUN_NAME, the name of run-job's Job), and both
#       stay in CLUSTER_ROOT/recall/<the Job>. It exits 0 for any recorded outcome. A Job that did
#       not end within its deadline and a minute, or whose container holds no exit status, and a
#       binary whose copy failed, record no check and exit 1, naming it. It takes no lock and deletes
#       no instance (cluster.sh instance ... delete NAME does).
#       Prepared launchers use --check-stage ABSOLUTE_DIR with --command-file and the original
#       four files, --check-version CONTENT_SHA, --check-file-version MAP_SHA, --check-binary-sha SHA,
#       --check-claim NAME and --check-claim-bytes N [--check-storage-class NAME].
#       They run the unchanged wrapper at its original source directory and stage path.
#       Their tokenless pod writes private output to one attempt-owned PVC, retained on every exit.
#       --recover reads that attempt's existing Job and claim metadata without running the check again.
#       --reconstruct-from PRIVATE_DIR --reconstruct-out RECORD_DIR filters collected output locally
#       and rewrites recall.json and recall.log; it calls no kubectl.
#       --check-limit L --check-stop S, given together, S at least 60s: L after the check's start
#       the writer sends SIGTERM to the launched meaning-recall-check.sh run process, which execs
#       the check, and sends its process group SIGKILL once more than S have passed with it running;
#       it appends LIMIT|... to outcome/signal, and recall.json keeps its numbers in limit. The
#       check answers with a P|kind|case|form|queries|mean|lowest|below_floor line for each form it
#       had read to the end, below_floor 1 or 0, or empty where a complete run would call the form
#       invalid; mean and lowest are both empty where every answer was marked. recall.json's outcome
#       is then miss where one is 1, its reason naming each such form, also where that form's control
#       had not run, else incomplete_at_limit, which is no pass; the reason also names each form with
#       an empty below_floor, which decides nothing. Without --dry-run either needs M and E lines of
#       the run the check was given, and incomplete_at_limit also exit 5, one E line and no unparsed
#       line; else the outcome is no_result, as what the check had read to the end is not known.
#       The writer passes the pod's own SIGTERM to that process; the pod's grace period is 90 s.
#       --check-sessions B, required for a prepared writer: the check connects with the
#       application_name a56-run:<the first 16 hex digits of RUN's SHA-256>, and once it has ended
#       the writer confirms within B, by loadgen recall-sessions through its scratch login, that
#       no backend of that tag, database and user still runs, cancelling then terminating any that
#       does; its private receipt replaces outcome/monitor.json, which held the tag before the check.
#       Private collection is a separate bounded tokenless read-only pod; local staging permits no
#       upload or claim deletion before approved durable retention is verified.
#   cluster.sh run-job --name RUN --namespace dispatch-scratch --image REF@sha256:DIGEST
#                  --active-deadline-seconds N [--create] [--own-names]
#                  --production-listener-namespace NS --production-dispatch-namespace NS [--production-context CONTEXT]
#                    | --production-unread WHY
#                  -- <cluster.sh args...>
#       Prints (and, without --create, never applies) the run's manifest: a v1 List of one batch/v1
#       Job and, when the
#       args name a local --mix, --phase-mix, --headroom-mix, --schedule, --plan, --reuse-copy or
#       --copy-record file,
#       a stand-in's sample (--chat-sample, --gateway-sample,
#       --broker-sample, --merge-window-sample, --embed-sample, --identity-sample, --legion-sample,
#       --file-store-sample), --github-fake-graphql-costs,
#       --webhook-rates, --background-base, --production-peak, --hot-set-relations, --graph-kinds,
#       --embed-query-delays, --production-answers, --production-tables, --neighbour-profile, prepare's and calibrate's --neighbour-schema, derive's and shape's
#       --prepare-record, --production-flags, --public-projects, --accept-private-projects, --mark-sql,
#       --guard-sql and --before-multiply-sql
#       (each of them, under keys
#       before-multiply-sql, before-multiply-sql-2, ...) or recall's --instance-file, --command-file
#       and --check-input (the last two each under its own name in a directory of its key), one
#       Secret holding them, mounted read-only, since several of them name projects. The gzip
#       --neighbour-schema and --github-fake-graphql-costs, and each file named *.gz, go in data as
#       base64; other inputs go in stringData. Files over
#       1 MiB, alone or together before base64 encoding, are refused, since Kubernetes holds one
#       Secret's decoded data to 1 MiB. Where --mix is a load by agents, it, --phase-mix and
#       --headroom-mix go in compressed, and the Job writes each out again with the caller's bytes.
#       The args take --private-projects none alone, and a project's key is refused before a manifest
#       is printed. A command that starts from production's data takes --public-projects FILE, checked
#       here as in the Job (copy): its age, and the projects that --reuse-copy's copy.json records.
#       --accept-private-projects FILE needs --create, since the printed manifest would hold its keys.
#       Carrying a sample needs loadgen sample-filter on PATH or the prebuilt
#       LOADTEST_CLUSTER_LOADGEN; in-cluster it uses the baked loadgen. Raw inputs stay unchanged;
#       only filtered timing/window fields enter the Secret, and its cap applies after filtering.
#       Each file flag keeps its key in the Secret and mounts at
#       /etc/loadtest-run-job/<flag>/<basename>, which replaces the caller's path in the Job's args;
#       each --db-reading NAME:EDGES:LIMIT=FILE carries FILE under the key db-reading-NAME, at
#       /etc/loadtest-run-job/db-reading-NAME/<basename>, the value's FILE in the Job's args.
#       With --ci-lane serve or --ci-backfill-commit, and --dispatch-commit, run-job makes the CI
#       lane's check of --ci-backfill-commit against that build and the checkout's head in its git
#       store (or, with no --ci-backfill-commit, that the build takes the spacing hook), resolves
#       the backfill commit's image (envoy:<commit>, else envoy:test-<commit>) and refuses a
#       --ci-backfill-image of another digest,
#       prints no Job where it refuses, and carries its record as --ci-backfill-check
#       ci-backfill-check/ci-backfill-check.json, which the Job takes only where the loadtest image
#       is of the checkout's head (The CI lane, replay-mix above). It refuses, printing no Job, args
#       that hold --ci-lane, --dispatch-commit, --ci-backfill-commit or --ci-backfill-image twice:
#       cluster.sh takes one as the flag and the other as a flag's value (--webhook-no-record
#       --ci-lane, say), or refuses it given twice, and run-job cannot tell which it checks.
#       The Job's pod carries the caller's session as up's pods do, and gives it to up as
#       DISPATCH_SESSION_ID.
#       Where the args are up's, tenfold's or all's, which start the copy's listeners, run-job reads
#       (get alone), before it prints, production's deployment envoy-listener in
#       --production-listener-namespace and its deployment dispatch-listener in
#       --production-dispatch-namespace, through --production-context or kubectl's current context. It prints no Job where the CPU or memory
#       in container envoy-listener's requests or limits is not what the args, or up's defaults, give
#       the copy's listener, naming both sizes and the option to give after --; nor where it cannot read
#       one, or the args give a size twice. --production-unread WHY, in place of the namespaces, makes no
#       read: WHY goes to standard error and into the Job's annotation
#       dispatch-loadtest/production-listeners-unread.
#       The Job:
#       serviceAccountName dispatch-scratch-runner (the one manifest that names a ServiceAccount)
#       with its token mounted, backoffLimit 0 (--retries N, for end-run alone, gives N), restartPolicy Never, activeDeadlineSeconds N, a pod
#       the cluster autoscaler may not evict (safe-to-evict false), the --image (the loadtest image,
#       built from packages/envoy/docker/loadtest.Dockerfile) carrying cluster.sh,
#       its manifests, kubectl, jq, a static loadgen and fixturebuckets, resources for cluster.sh
#       alone, and the command cluster.sh <args...> in
#       in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1), with the --image as LOADTEST_IMAGE, whose
#       loadgen server-log keeps each server's log in its pod, with LOADTEST_LOG_RUN
#       (i<4 digits>-<number>), which each command that starts a copy requires and without which
#       run-job prints no manifest of one, as --log-run, and
#       with LOADTEST_JOB_DEADLINE_SECONDS=N: in such
#       a Job, tenfold, all and up give the runner's Job and the restore's Job that deadline in place
#       of their own 12 and 24 hours, since the restore, the copy and the replay all run while the
#       runner made by up lives. In such a Job the copy's multiply must end before the Job's
#       deadline by the time the steps after it may take: the 1800 s of the reads before migrate,
#       the migrate's deadline and its 300 s
#       wait, the probe projects' 1.5 h, seed-finish's 4 h, the copy's ranking's 1.5 h,
#       the replay's lists (1 h, twice with --background-multiple) and --duration (tenfold's), and
#       30 min for the replay's roll and the teardown.
#       The note before the multiply gives each part. That end is the multiply's limit in place
#       of its own 24 hours, and its loadgen copy -end-by, so it stops after a replica once the
#       replicas left, each as long, would end it later. The output is plain YAML with no credential,
#       but it holds the files of the args, and so the keys of projects: write it to a file that you
#       alone can read, and put it into no comment and no log. Submit it with kubectl create -f:
#       kubectl apply's copy of each object in an annotation
#       passes that annotation's 256 KiB limit for a Secret holding a day's mix.
#       --create creates the List itself (kubectl create -f -) in place of printing it, and prints
#       the Job's name once it is made; an object of that name already there is not replaced.
#       --own-names gives the run a name of its own, RUN, which the Job's command reads from
#       LOADTEST_RUN_NAME: the run's lock and every object of its copy take the prefix RUN-, so
#       runs given names of their own go at once in one namespace, each with its own lock, NATS hub,
#       Dispatch, listener, runner and stand-ins and, with its database in the cluster, its own
#       Postgres (RUN-postgres, its claim RUN-data-RUN-postgres-0 and its login RUN-postgres-credentials),
#       so several runs can each start from a claim of one VolumeSnapshot (tenfold --from-snapshot). The
#       copy's target guard holds such a run to its own lock and its own Postgres Service. RUN is then
#       at most 30 characters. A later Job that takes the run over (tenfold --take-over) is given the
#       same --name and --own-names, once the first Job is deleted. The runs share the namespace's quota,
#       which each up reads before it makes its claims, so start one after the other's claims stand.
#       Prepare, replay and step output frames use that Job name as their run id; retrieve them
#       with job-files-fetch -job RUN -run RUN. Without --own-names, frames use the generated
#       lt-... run id. The run id for local directories and teardown stays generated in both cases.
#
# An image for a commit
# Outside in-cluster mode, up resolves --dispatch-commit to
# ghcr.io/cybermonklabs/legion/envoy:<full sha> by digest, or else to envoy:test-<full sha>.
# These listener images do not supply run-job's loadtest image: give --image a separately built
# digest from packages/envoy/docker/loadtest.Dockerfile, containing cluster.sh, its
# manifests, kubectl, jq, loadgen and fixturebuckets. A listener candidate tag does not imply
# a corresponding loadtest tag.
# If neither envoy image is available, up refuses before creating anything and looks for the
# newest first-parent ancestor with a production image. The CI lane's --ci-backfill-commit takes
# the same two images in the same order, and never an ancestor's.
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
# reads none: it takes each image's digest as given (--listener-image, --nats-image, the pinned images and
# manifests/nats.yaml's) and refuses an image without one, which the submitter resolves before it
# submits the Job. The copy's manifests name no ServiceAccount but the restore
# Job's (the restore identity's, the one account that may read the dump's bucket), so their pods run
# as the namespace's default account (dispatch://INFRA-7289/comment/21be0339-8d74-429d-8a28-4110f39f0ff6).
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
# its binary carries open on the copy's Dispatch at its Service, each of its row's size with
# its row's sockets, each socket typing at --updates-per-minute. It runs in a batch/v1 Job of the
# copy's namespace, the Job drive (manifests/drive.yaml: 4 CPU / 8Gi, its container asleep until
# the Job's deadline, the drive's warm-up and measured time and 30 minutes more), never in this
# pod and never in the runner pod, so its CPU and memory are its own and no load's. cluster.sh
# creates the Job, waits for its pod to run, copies the run's loadgen into it (kubectl cp), and
# starts loadgen open-docs there on its embedded reading, as runner_start starts a runner job,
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
# (`open-docs: holding <n> documents, <k> sockets`, every socket synced) or, at the warm-up's end,
# the line of the documents and sockets it holds then, which open-docs-judge's reached clause
# judges and the step's log names. A drive that ends before either, or prints neither within its
# warm-up and 15 min more, fails the step (step-failed.json kind open_docs) with no load sent, its
# log named. The pre-window phase's step 3 takes the holding line alone: its rooms have no judge.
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
# Dispatch's identity at the copy's listener: dispatch-listener takes a send's role mark from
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
# (natscred.ServiceLoginRenewBefore). Once the copy is up, up checks that dispatch-listener admits that
# token and, where its build reads role marks, takes a send's role mark from it
# (check_dispatch_identity), and stops naming dispatch-listener's answer when it does not: the
# replay's role-routed issues need it.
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
# topology's measured loads at multiple 1 (HUB_WRITE_BYTES_PER_SECOND, 435,913 B/s) at
# --background-multiple M over the pre-window phase T and at --rate-multiple R over the window's
# --warmup w (default 30 s) and its --duration W, under the store watch's 80% stop line:
# ⌈435,913 × (R × (w + W) + M × T) / 0.8⌉ bytes in whole GiB. up alone makes the 37Gi default
# (R = M = 10, T = W = 1 h); tenfold sizes the claims from its own inputs, never below 20Gi for
# NATS's own state, the KV buckets and the Raft logs, before up, which refuses claims the
# namespace's quota cannot hold beside the Postgres claim, naming the inputs. --nats-volume makes
# them larger (tenfold refuses one below its own size), since a persistent disk's rate grows with its
# size (docs.cloud.google.com/compute/docs/disks/performance): 20Gi of pd-ssd (premium-rwo) allows
# 6,600 IOPS and 249 MiB/s, and 1467Gi is the first claim whose disk allows what production's
# pd-balanced 2872Gi does, 20,232 IOPS and 944 MiB/s, on a machine that can use it. replay-mix refuses,
# before anything starts, a run whose inputs need more than the copy's claims, naming T, the
# window, the claim and the bytes. state.json keeps the claim (hub_claim_gi). After its applies up
# waits 120 s for the hub's claims, and dies naming those still missing, their size and the run's
# sum of claims, since a quota that other claims took after up read it refuses them and
# the hub's rollout would wait its whole time. JetStream's max_file_store (1646Gi, production's rule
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
# envoy-dispatch migrate), settings_table (the names its envoy-dispatch settings lists, null
# for a build with no settings subcommand), migrate_job (false under --no-migrate-job), outbox_lane_window
# (up --outbox-lane-window's N, else null), unindexed_documents (--unindexed-documents' N, else null), listener_cpu, listener_memory, dispatch_listener_cpu and
# dispatch_listener_memory (the listeners' sizes), listener_compute_class (--listener-compute-class, null
# for none), access_accounts (true once a mix needs
# DISPATCH_ACCESS_ACCOUNTS, up's help), seed_image (tenfold
# --seed-image's build, else null), stub_chat (the answerer's stand-in's answer time, as loadgen
# stub-chat -describe gives it for --chat-sample or --chat-no-record), stub_model_gateway (Rewrite
# and Define's stand-in's, for --gateway-sample or --gateway-no-record, likewise), stub_broker (the
# secrets broker's stand-in's, for --broker-sample or --broker-no-record), stub_merge_window (the
# merge window's stand-in's, under --github-fake, likewise), stub_identity (the sign-in stand-in's,
# for --identity-sample or --identity-no-record), named_days (each sample flag up was given and its
# named day, "FROM TO"), sign_in_issuer_ip (the cluster IP of Service
# stub-identity, which each Dispatch pod resolves accounts.google.com to),
# checked_copy (the id of the copy that the run last made or checked), made_up_template (the template
# database that dispatch was last made from in place of production's data, or that seed makes from it;
# a restore removes it),
# secrets.stub_chat_token and secrets.stub_broker_token (the stand-ins' throwaway tokens),
# secrets.sign_in_client_secret (the sign-in client's throwaway secret), secrets.push_vapid_key (the
# run's Web Push key, 32 random bytes as unpadded base64url, production's form) and, once a
# seed or a replay-mix has started the stub embedder, stub_embed and stub_embed_documents (its
# answer times, likewise, stub_embed with query_delays: {sha256, lines} of --embed-query-delays'
# FILE where one was given), secrets.stub_embed_key, while it runs stub_embed_job (its runner job),
# stub_embed_host and stub_embed_deployment (the embedder that made the copy's vectors, read at the
# stub embedder's first start) and stub_embed_ip (the cluster IP of Service stub-embed, which each
# Dispatch pod resolves stub_embed_host to), and, while Dispatch calls the session list's front,
# session_list (its record in stand-ins.json: how many sessions are registered and how many added),
# beside session_list_job, the runner job of the last front a replay-mix started.
# The directory has the binaries staged in the runner (loadgen and, when built, envoy-dispatch
# and browsertype), seed.json, and Postgres's settings and version.
# seed.meta.json records migration (highest version), build_commit (Dispatch commit; null for a
# seed tenfold --seed-image's build made), build_image (the image that made it), created_at (seed
# start time in UTC) and seed_seconds (elapsed time). counts holds projects, issues,
# comments, artifacts, artifact_versions, ref_targets, ref_target_versions, ref_sources,
# artifact_refs and events.
# logs/ holds heartbeat.log, sampler.log, seed.log, seed-finish.log, replay-restore.log
# (pg_restore output), the reset records redeploy-<commit>-reset.json and tenfold --seed's
# seed-reset.json, each migrate Job's whole log, migrate-<deployment>.log, the last lines of a
# --rollback-after-ddl server that was not ready, rollback-<commit>.log, and private.log, what psql,
# loadgen and a pod's commands said on a database from a dump (source_private).
# rollout-<commit>.json is cluster.sh rollout's record, as replay-mix's rollout.json below.
# cgroup.jsonl holds each container's samples every 5 s, and every second from the envoy-dispatch
# container of an api pod, every Dispatch pod's of every replica: at, role, deployment (a Dispatch
# pod's Deployment, "" for any other), pod, container, usage_usec, throttled_usec, nr_periods, nr_throttled, cpu_max,
# memory_current, inactive_file, memory_max, uptime_s and cpu_model (the node's /proc/uptime and
# first model name of /proc/cpuinfo, read once as the exec stream starts; null and "" where they
# were unread) and diskstats (device, writes and sectors_written of each whole disk in the node's
# /proc/diskstats, where the container can read it; no partition, loop or ram device), or an
# error with no numbers. On a run through the Auth Proxy its roles dispatch-sql-proxy (of every
# Dispatch pod) and runner-sql-proxy are the proxies' containers.
# hub-store.jsonl holds each hub pod's data volume every 20 s: at, pod,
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
# A replay-mix step keeps migrate-jobs.json ({jobs: [state.json's copy.migrate_jobs, each without
# its error]}), which the judge reports; the Jobs' logs stay in the run's stage-logs/.
# A replay-mix step also keeps layout.json: {layout, deployments: [{name, roles, replicas, cpu,
# memory, pools}], pods: [{pod, deployment, roles}], bus: {image, servers, claim_gib, storage_class},
# listeners: [{name, image}], version_pass: {value, set}}, each Dispatch Deployment with its pod size and pool sizes,
# each Dispatch pod the step saw, the hub and listeners present in that window, and DISPATCH_VERSION_PASS, which every
# server of a build that lists it gets as off; background-start.json
# and background-end.json, loadgen background's counts of each loop's owed work (see `loadgen
# background -h`), and for a run of --background-multiple the pre-window phase's phase.json
# ({multiple, duration, embed_pending, stub_embed, pods: [{pod, deployment, scaled_at,
# gone_at}]}), background-before.json, background-drain.json and background-held.json, phase/ (step
# 3's loadgen run directory, with loadgen webhooks' webhooks.json) and, given --background-base,
# background-base.json; webhooks.json, the window's webhook sender's record (--webhook-rates);
# pr-subscribers.json, loadgen pr-subscribers' record of the subscribed pull requests and their
# sessions (see `loadgen pr-subscribers -h`), under --github-fake; on a copy of a seed,
# attribution-passes.json, the window's attribution passes and the staging (see `loadgen
# attribution-passes -h`); bus-stream.json, `nats stream info ENVOY_NOTIFICATIONS --json` read
# through nats-box once the copy is up, whose allow_batched, allow_atomic and
# dispatch.stream-generation metadata the report names, with allow_batched_set_by_setup: true where
# up --bus-allow-batched set allow_batched, outbox_lane_window_set_by_setup: N where up
# --outbox-lane-window set N, and dispatch_pods [{pod, outbox_lane_window}], each Dispatch pod's
# DISPATCH_OUTBOX_LANE_WINDOW as its spec gives it, null where it has none, which the report names
# too (a failed read of the stream or of the pods leaves none, which the judge finds unmeasured);
# outbox-healthz.json, each Dispatch pod's /healthz before any load (up --outbox-lane-window above),
# and outbox-watch.jsonl, each pod's envoy_dispatch_outbox_oldest_unsent_seconds, sends
# (envoy_dispatch_outbox_send_seconds_count) and lane runs by outcome
# (envoy_dispatch_outbox_windows_total), read every 10 s from then to Dispatch's stop after the
# window, which the report's outbox lines read; outbox-dump.json, once a run, where a read of those
# series (each round, and once more before Dispatch's stop or a failed step's teardown) finds the
# oldest unsent event 60 s old or more and the sends, summed over the pods that answered, unchanged
# for 60 s (a change in those pods counts as a send): replay-mix then sends SIGQUIT to each Dispatch
# pod's envoy-dispatch, standbys first and last the holder, the pod whose newest "dispatch outbox:
# took|released|lost the publisher hold" line is the latest took, and saves the end of each dumped
# server's log, its last 32 MiB, as goroutines-<pod>.log, naming each pod, its role and the time in outbox-dump.json, the
# report's outbox.dump line and the run's log;
# ci-lane.json, the CI lane as the run read it (The CI lane, replay-mix above): copied (the latest
# control as restored, {generation, op, serving}, null for a build with no ci_lane_serving),
# switched and why, suspended and activated (the generations the run recorded), backfill
# ({started_at, ended_at, heads_listed, heads_written, objects_published, last_line, spacing,
# fake_core_limit, fake_core_limit_after, fake_ci_made_at, commit, image, pod, measured_commit[,
# head, check]}, heads_written being the heads it read, spacing the one its log names, else 1s, the
# fake's limits the ones it answered, commit, image and pod the build and pod that ran it, and
# for a backfill commit the checkout's head its hook files come from and its check against the
# measured build) and window ({at, mode: legacy|serving,
# check_runs}), which the report's ci_lane.mode line gives; ci-backfill.log, a switch's backfill
# log, kept on the worker;
# stand-ins.json, each stand-in's answer time and what it served in the window, from the window's
# opening (loadgen run -stand-ins, which reads each stand-in of the runner pod at 127.0.0.1, since
# that pod does not reach itself through its own Services) to the replay's end (stand_in_served);
# where the opening's count is missing, served is not alive, and its from_before_warmup holds the
# counts from before the warm-up to that end (replay_stand_ins:
# merge_window, chat, model_gateway, identity, secrets_broker, embed, embed_documents, legion,
# file_store and session_list, each {answer_time: "sample", day, source, answers, p50_seconds,
# p95_seconds}, {answer_time: "listener", sessions}, session_list's own, or {answer_time: "fallback",
# latency, why[, query_delays: {sha256, lines}]}, with served: {alive, answered, refused, abandoned,
# failed_publishes}, and published for one that publishes (legion), a stand-in the run did not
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
# pods.json, [{pod, address, start_time, ended, final_log}], each Dispatch pod the step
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
# The names the copy answers to are fixed, after the prefix of a run with a name of its own (run-job
# --own-names) -- the Job runner and the pod postgres-0, the
# deployments dispatch, listener and dispatch-listener, the lock ConfigMap -- except the runner Job's one pod, whose
# generated name up resolves once and records in state.json (runner_pod, RUNNER_POD), so each name
# reaches whatever run holds the namespace now and the runner pod reaches this run's own pod.
# Everything that writes into, kills in or removes from them goes through six
# helpers, each of which reads the lock first (copy_is_ours) and does nothing unless that read
# names this run or finds no lock: runner_exec and postgres_exec (every kubectl exec that
# writes, kills or removes in the runner or in postgres-0, the replay's two long streams among
# them, which carry the bound kube's 300 s would cut them at: runner_exec -t and postgres_exec
# -t, and the copy's credentials written for a job, by runner_start -c and replay_checksum),
# psql_write (through postgres_exec), runner_put (the kubectl cp into the runner), scale_to
# (the deployments dispatch, listener and dispatch-listener) and runner_stop (a runner job sent SIGTERM, or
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
#   resourcequotas: list
#   replicasets.apps: get, list
#   endpointslices.discovery.k8s.io: list
# down names these kinds one by one (never `kubectl get all`, which requires listing kinds such as
# replicationcontrollers and daemonsets that the load-test Role may not hold).
#
# Operator tools: kubectl, jq, curl, gh, go, setsid, timeout, tar, gzip, base64, sha256sum,
# uv (collect), git (up), python3 3.9 or later (up --stored-order-source) and dispatch (collect
# --upload-issue). For replay-prepare downloads,
# set DISPATCH_URL and DISPATCH_TOKEN_FILE. Set LOADTEST_REPLAY_ISSUE even with --from-dir, since
# the manifest does not name the issue. In-cluster mode needs no gh, go or git; run-job needs jq,
# when carrying samples loadgen sample-filter (PATH or LOADTEST_CLUSTER_LOADGEN), and with
# --ci-lane serve or --ci-backfill-commit git and curl.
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
# shellcheck source=packages/envoy/loadtest/cluster/cilane.sh disable=SC1091 # followed under shellcheck -x
source "$here/cilane.sh"
# shellcheck source=packages/envoy/loadtest/cluster/held.sh disable=SC1091 # followed under shellcheck -x
source "$here/held.sh"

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
RUN_NAME=${LOADTEST_RUN_NAME:-} RUN_NAME_MAX=30
P=${RUN_NAME:+$RUN_NAME-}
JOB_DEADLINE_SECONDS=${LOADTEST_JOB_DEADLINE_SECONDS:-} RUNNER_DEADLINE_SECONDS=43200 JOB_STARTED=${LOADTEST_JOB_STARTED:-$EPOCHSECONDS}
COPY_PROBE_SECONDS=5400 COPY_SEED_FINISH_SECONDS=14400 COPY_RANK_COPY_SECONDS=5400 COPY_END_ROLL_SECONDS=1800
job_pod_deadline() {
  if [[ " prepare derive shape calibrate tenfold all up " == *" ${CMD:-} "* ]] && [ -n "$JOB_DEADLINE_SECONDS" ]; then
    [[ $JOB_DEADLINE_SECONDS =~ ^[1-9][0-9]{0,6}$ ]] ||
      die "$CMD: LOADTEST_JOB_DEADLINE_SECONDS '$JOB_DEADLINE_SECONDS' is not a whole number of seconds: the run-job Job's own deadline, which its pods take"
    echo "$JOB_DEADLINE_SECONDS"
  else
    echo "$1"
  fi
}
LOCK=${P}dispatch-loadtest-lock RUN_STATE_SECRET=${P}loadtest-run-state
# A pod can wait long for its node: the quota that the region's node pools share can hold a new one back.
POD_WAIT_SECONDS=2700
STALE_SECONDS=900
LOCK_READ_TRIES=3
LOCK_READ_RETRY_SECONDS=2
RUNNER_STOP_GRACE_SECONDS=120
# Ten times production's sessions took 10 minutes to register before a replay's warm-up.
RUNNER_RUN_SLACK_SECONDS=2700
# At ten times a replay makes its lists from the copy for 20 to 40 minutes before it sends any load.
REPLAY_LISTS_SECONDS=3600
REPLAY_LISTS_POLL_SECONDS=5
SEED_EMBED_DRAIN_SECONDS=7200
RUNNER_WORK_SPARE_BYTES=$((1 << 30))
RUN_LABEL=dispatch-loadtest/run
ROLE_LABEL=dispatch-loadtest/role
BUILD_LABEL=dispatch-loadtest/build
LIVE_PODS=--field-selector=status.phase!=Succeeded,status.phase!=Failed
RUNNER_POD=""
SOURCE_DATA=""
LEGION_REPO=cybermonklabs/legion
ENVOY_IMAGE_REPO=ghcr.io/cybermonklabs/legion/envoy
PG_IMAGE=mirror.gcr.io/library/postgres:18.7-bookworm@sha256:d010eedf02d9fddccef1645e12d6ea4154b2b412606e130bc2149740613fcbc0
PG_EXTENSIONS_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
SOCAT_IMAGE=mirror.gcr.io/alpine/socat:1.8.0.3@sha256:beb4a68d9e4fe6b0f21ea774a0fde6c31f580dde6368939ed70100c5385b015e
RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
IN_CLUSTER=${LOADTEST_CLUSTER_IN_CLUSTER:-}

failure_class() {
  local code
  code=$(LC_ALL=C sed -nE 's/.*(\(SQLSTATE |(ERROR|FATAL|PANIC):  )([0-9A-Z]{5})(\)|: ).*/\3/p' | tail -n 1) || code=""
  case $code in
    '') echo unclassified ;;
    08*) echo database-connection ;;
    22*) echo data-value ;;
    23*) echo constraint ;;
    40*) echo transaction-conflict ;;
    42*) echo schema-or-permission ;;
    53*) echo server-resources ;;
    57014) echo statement-timeout ;;
    57*) echo server-stopped ;;
    *) echo other-database-error ;;
  esac
}

failure_facts() {
  local file=$1 class image=""
  if [ "${2:-}" = runner ]; then
    class=$(kube_read exec "$RUNNER_POD" -c runner -- tail -n 40 -- "$file" 2>/dev/null | failure_class) || class=unread
  else
    class=$(tail -n 40 -- "$file" 2>/dev/null | failure_class) || class=unread
  fi
  [ ! -f "${STATE:-}" ] || image=$(jq -r '.images.dispatch // ""' "$STATE" 2>/dev/null) || image=""
  printf 'class %s, stage %s, image %s, at %s' "$class" "${LOADTEST_TENFOLD_STEP:-${CMD:-none}}" "${image:-unread}" "$(utc_now)"
}

# log_said LINES FILE: FILE's last LINES on one line, or, on a database that came from a dump, whose
# text an error can quote, only its failure_facts and its path.
log_said() {
  if [ -n "$SOURCE_DATA" ]; then
    printf '%s; its private log is %s ' "$(failure_facts "$2")" "$2"
  else
    tail -n "$1" -- "$2" 2>/dev/null | tr '\n' ' '
  fi
}

if [ -n "$IN_CLUSTER" ]; then
  die_context() {
    local word words
    read -ra words <<<"$1"
    for word in "${words[@]}"; do
      while [[ $word == *[\;,:.\)] ]]; do word=${word%?}; done
      if [[ -n ${RUN_DIR:-} && $word == "$RUN_DIR"/*.log && $word != */../* && -f $word && ! -L $word ]]; then
        printf '%s: %s is private and is not printed: %s\n' "${0##*/}" "$word" "$(failure_facts "$word")" >&2
      elif [[ $word == /work/logs/*.log && ${word#/work/logs/} != */* && -n "$RUNNER_POD" ]]; then
        printf '%s: %s in the runner pod is private and is not printed: %s\n' "${0##*/}" "$word" "$(failure_facts "$word" runner)" >&2
      fi
    done
  }
fi
INCLUSTER_LOADGEN=/usr/local/bin/loadgen
INCLUSTER_FIXTUREBUCKETS=/usr/local/bin/fixturebuckets
declare -A INCLUSTER_IMAGES=()
RUNJOB_SERVICE_ACCOUNT=dispatch-scratch-runner
RUNJOB_CLUSTER_SH=/usr/local/bin/cluster.sh
RUNJOB_CPU_REQUEST=500m RUNJOB_CPU_LIMIT=1
RUNJOB_MEM_REQUEST=512Mi RUNJOB_MEM_LIMIT=1Gi
RUNJOB_EPHEMERAL=10Gi
RUNJOB_SAMPLE_SCRATCH=""
ACCOUNT_TOKEN_AUDIENCE=envoy-listener-loadtest
ACCOUNT_TOKEN_LIFETIME=168h
MANIFEST_TYPES='application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.docker.distribution.manifest.v2+json,application/vnd.oci.image.manifest.v1+json'
SAMPLE_ROLES=(dispatch pprof postgres nats-0 nats-1 nats-2 listener dispatch-listener runner)
HUB_PODS=(nats-0 nats-1 nats-2)
HUB_DATA_MOUNT=/data HUB_MONITOR_PORT=8222
HUB_STORE_POLL_SECONDS=20
HUB_STORE_STOP_PCT=80
HUB_STORE_READINGS=hub-store.jsonl
HUB_STORE_STOP=hub-store-stop.txt
HUB_STORE_CUT_STEP=hub-store-cut-step.txt HUB_STORE_CUT=hub-store-cut.txt
HUB_STORE_FILE=hub-store.json
HUB_STORE_STOPPED=""
HUB_STREAM_EVERY_POLLS=3 HUB_STREAM_READINGS=hub-streams.jsonl
HUB_WRITE_BYTES_PER_SECOND=435913
REPLAY_WARMUP_SECONDS=30
REPLAY_WARMUP_MAX_SECONDS=1800
HUB_CLAIM_DEFAULT_GI=37
LISTENERS_JSON='["listener","dispatch-listener"]'
HUB_CLAIM_FLOOR_GI=20
HUB_CLAIM_GI=$HUB_CLAIM_DEFAULT_GI HUB_CLAIM_WHY="" HUB_CLAIM_BYTES=""
HUB_CLAIM_WAIT_SECONDS=120
HUB_CLAIM_POLL_SECONDS=10
PG_DATA_MOUNT=/var/lib/postgresql/copy
PRODUCTION_MAX_CONNECTIONS=2000
PG_LARGE_CPUS=64
PG_POD_PSQL=(env "PGOPTIONS=-c statement_timeout=0" psql -X -U dispatch)
PG_VOLUME_DEFAULT=100Gi
PG_LOG_VOLUME_DEFAULT=64Gi
PG_CPU_DEFAULT=32
PG_MEMORY_DEFAULT=208Gi
PG_COMPUTE_CLASS_DEFAULT=dispatch-scratch-db
RUNNER_CPU_DEFAULT=8
RUNNER_MEMORY_DEFAULT=16Gi
PG_CLAIM_FILL=0.7
SOURCE_SIZE_GIB_DEFAULT=642.6
TENFOLD_CLAIM_MULTIPLE=7
RESTORE_SERVICE_ACCOUNT_DEFAULT=dispatch-copy-restore
RESTORE_DUMP_MOUNT=/dump
RESTORE_CA_FILE=${SSL_CERT_FILE:-/etc/ssl/certs/ca-certificates.crt}
GOOGLE_API_ADDRESS=199.36.153.8
RESTORE_SECONDS=86400
SQL_POD_SERVICE_ACCOUNT=default
SQL_POD_PSQL_SECONDS=86400
PREPARE_FILL_SQL="select case when done then 'done' when paused then 'paused' else 'filling' end from public.meaning_vectors_fill where singleton"
PREPARE_SEARCH_BUILD_SQL="select (select count(*) from pg_locks l where l.locktype = 'advisory' and l.database = d.oid and l.objsubid = 1 and (l.classid::bigint << 32 | l.objid::bigint) = x'5352434849445842'::bigint), (select count(*) from pg_stat_progress_create_index p where p.datid = d.oid and p.relid = to_regclass('public.search_items')) from pg_database d where d.datname = current_database()"
PREPARE_SEARCH_BUILD_START_RE='msg="dispatch: [^"]*(builds|building) (them|the search indexes) in the background'
PREPARE_SEARCH_BUILD_END_RE='msg="dispatch: (built the search indexes in the background|another process built the search indexes)'
PREPARE_SEARCH_BUILD_FAILED_RE='msg="dispatch: the background build of the search indexes failed'
PREPARE_SEARCH_BUILD_FAILURES=3
PREPARE_SEARCH_INDEX_SQL="select pg_get_indexdef(to_regclass('public.search_items_search'))"
PREPARE_SEARCH_LEFT_SQL="select to_regclass('public.search_items_search_next') is not null, to_regclass('public.search_items_search_old') is not null"
SEARCH_INDEX_HEAD_DEFINITION='USING gin (project_key, kind, search) WITH (fastupdate=off)'
PREPARE_FILL_SECONDS=14400 PREPARE_FILL_POLL_SECONDS=30 PREPARE_M1_LIFE_DEFAULT=12h PREPARE_M1_MARGIN_SECONDS=300
PREPARE_GRAPH_BUILD_TIMEOUT_DEFAULT=20h PREPARE_GRAPH_BUILD_MARGIN_SECONDS=1800 PREPARE_GRAPH_BUILD_TIMEOUT=""
SEED_FINISH_TIMEOUT=1h
PREPARE_M1="" PREPARE_M1_ADDRESS="" PREPARE_M1_SECRET="" PREPARE_M1_PID="" PREPARE_M1_DELETE_AFTER=""
RENDER_WITHOUT_GITHUB_FAKE=""
SCRATCH_SQL_IMAGE_DEFAULT=gcr.io/google.com/cloudsdktool/google-cloud-cli@sha256:98c1ee595323614b2047419ac313080c65c033d166eca1f8d642ea6925d47a25
SCRATCH_SQL_VERBS=" create clone set restart failover stop start delete "
SCRATCH_SQL_WAIT_SECONDS=7200
SCRATCH_SQL_MARGIN_SECONDS=$POD_WAIT_SECONDS
SCRATCH_SQL_POLL_SECONDS=10
SCRATCH_CLONE_TRIES=3 SCRATCH_CLONE_PAUSE_SECONDS=300
SCRATCH_DELETE_AFTER_MAX_HOURS=36
SCRATCH_PART_MAX=39
SCRATCH_CHECK_ADDRESS=192.0.2.1
SCRATCH_SQL_IMAGE="" SCRATCH_TOOL_CONFIGMAP="" SCRATCH_TOOL_KEY="" SCRATCH_PREFIX="" SCRATCH_SQL_RECORD="" SCRATCH_SQL_NAME="" SCRATCH_SQL_RETRY="" SCRATCH_SQL_DIR=""
SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="" SCRATCH_DELETE_AFTER=""
SCRATCH_DEFAULT_FLAGS=" shared_buffers effective_cache_size "
CATALOG_SECONDS=900
CATALOG_POLL_SECONDS=5
RECALL_POLL_SECONDS=5
RECALL_TAIL_LINES=200
RECALL_COPY_WAIT_SECONDS=900
RECALL_READY_MAX_DEFAULT=30m
PREWARM_KINDS=" restart stop "
PREWARM_READY_SECONDS=1800
SHAPE_PREWARM_POLL_SECONDS=10
SHAPE_RESTART_LEAD_SECONDS=180
SHAPE_PAST_60_LIFE_MARGIN_SECONDS=1800
SHAPE_GRAPH_INTERVAL=5s
SHAPE_GRAPH_STALL_AFTER=30m
SHAPE_GRAPH_EXEC_MARGIN=600 SHAPE_GRAPH_NO_DEADLINE_SECONDS=86400
PREWARM_LOG_PATTERN_DEFAULT='meaning vector'
GRAPH_BOUND_RE='^[a-z_]+>=?[0-9]+$'
DISPATCH_ENV_NAME_RE='^[A-Z_][A-Z0-9_]*$'
DISPATCH_ENV_JSON='{}' PRODUCTION_ENV_JSON='{}' BUILD_SETTINGS="" SHAPE_UPKEEP=null
UPKEEP_LINES_FILE=index-upkeep.json
SHAPE_SEARCH_P95_MAX_S=1
SHAPE_WARMUP_MIN_SECONDS=1800
SHAPE_CACHE_WARMUP_SECONDS=7200
SHAPE_NETWORK_SECONDS=300
SHAPE_WARMUP_END_FILE=/work/steps/shape/warmup-done
NEIGHBOUR_CONNS_DEFAULT=64
NEIGHBOUR_DRIVING_LINE='neighbour-drive: driving '
NEIGHBOUR_START_SECONDS=600
NEIGHBOUR_FROM_FILE=warmup-from
NEIGHBOUR_AFTER_SECONDS=120
# A window on the full clock minute opens up to this long after its warm-up.
FULL_MINUTE_SECONDS=60
NEIGHBOUR_STOP_SECONDS=120
AFTER_HOUR_POLL_SECONDS=30
AFTER_HOUR_BEFORE_TRIES=200
AFTER_HOUR_SLACK_SECONDS=900
AFTER_HOUR_BEFORE_LINE='after-hour: counted before the restart'
AFTER_HOUR_FILE=after-hour.json
AFTER_HOUR_READY_FILE=after-ready.json
QUEUE_COUNT_FILE=queue-count.json
KEPT_PERIODS_FILE=kept-periods.json
KEPT_LINES_FILE=kept-lines.json
KEPT_LINES_GZ_FILE=kept-lines.jsonl.gz
KEPT_HOUR_GAP_AFTER_SECONDS=60
CONNECTION_MEMORY_STATES_FILE=connection-memory-states.json
CONNECTION_MEMORY_COUNT_SECONDS=60
CONNECTION_MEMORY_STATE_SECONDS=300
CONNECTION_MEMORY_STEP="" CONNECTION_MEMORY_SPLIT_STEP="" CONNECTION_MEMORY_DRAIN_AT="" CONNECTION_MEMORY_LOST=""
ROUND_TRIP_BEFORE_FILE=round-trip-before.json
ROUND_TRIP_AFTER_FILE=round-trip-after.json
ROUND_TRIP_STEP="" SHAPE_READ_FILES=()
AFTER_HOUR_STEP="" AFTER_HOUR_BOUND_S="" AFTER_HOUR_SEEN=" " AFTER_HOUR_STREAM_PIDS=() AFTER_HOUR_PODS='[]' AFTER_HOUR_LOST="" AFTER_HOUR_RC=""
SHAPE_PAUSE_START_S=""
REPLAY_STOPPING_AT="" REPLAY_STOPPED_AT="" REPLAY_KILLED_POD="" REPLAY_KILLED_AT=""
REPLAY_MEAN_RATE="" REPLAY_LOADGEN=(/work/loadgen run) REPLAY_LOGIN=-C REPLAY_EXTRA_SECONDS=0 FAILOVER_INSTANCE=""
SWAP_STEP=swap-index
SWAP_FILE=swap-index.json
SWAP_BOUND_SECONDS=7200
SWAP_ASK_SECONDS=3600
SWAP_POLL_SECONDS=30
SWAP_REPLAY_DURATION=100m
SWAP_KILL_AT=5m
SWAP_MAIN_READ='CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)|t'
SWAP_BUILT_RE='msg="dispatch: built the search indexes in the background'
SWAP_BUILDING_RE='msg="dispatch: building a search index"'
SWAP_START_RE="$SWAP_BUILDING_RE index=search_items_search_next"
HUB_STORE_RESERVE=hub-store-reserve.txt
read -r -d '' SWAP_INDEX_BACK_SQL <<'SQL' || true
\timing on
drop index concurrently if exists search_items_search;
create index concurrently search_items_search on search_items using gin (search) with (fastupdate = off);
select pg_get_indexdef(i.indexrelid), i.indisvalid from pg_index i where i.indexrelid = 'search_items_search'::regclass;
SQL
SWAP_MODE="" SWAP_BYTES="" SWAP_NOT_RUN="" SWAP_ASKED_AT="" SWAP_ENDED="" SWAP_WHY="" SWAP_ENDED_S="" SWAP_STOPPED_S=""
SWAP_SCALE_UP_S="" SWAP_SERVERS_STOPPED_S="" SWAP_BACK_START_S="" SWAP_BACK_END_S="" SWAP_BOUND_END_S="" SWAP_BACK_READ="" SWAP_PSQL_TIMES='[]'
SWAP_START_LINE="" SWAP_END_LINE="" SWAP_FAIL_LINE="" SWAP_PODS_SEEN='[]' SWAP_DEF="" SWAP_NEXT=null SWAP_OLD=null SWAP_SQL_POD=""
CALIBRATE_TIERS=" db-custom-32-212992 db-custom-48-319488 db-custom-64-425984 db-custom-96-638976 "
CALIBRATE_DIR=/work/steps/calibrate
CALIBRATE_TRIAL_START="" CALIBRATE_TRIAL_MINUTES=""
BASELINE_DOCUMENTS_DEFAULT=130089
BASELINE_COMMENTS_DEFAULT=268870
BASELINE_ASKS_DEFAULT=13293
DISPATCH_MEMORY_DEFAULT=32Gi
ROLL_SECONDS=$POD_WAIT_SECONDS
ROLL_HOLD_SECONDS=60
ROLL_REMOVAL_SECONDS=120
LISTENER_SIZE_FLAGS=(listener-cpu listener-memory listener-compute-class dispatch-listener-cpu dispatch-listener-memory)
LISTENER_SIZES_DEFAULT='{"listener_cpu": "2", "listener_memory": "3Gi", "listener_compute_class": null, "dispatch_listener_cpu": "500m", "dispatch_listener_memory": "1Gi"}'
DISPATCH_CPU_DEFAULT=16
DISPATCH_WORKER=${P}dispatch-worker
POOL_SETTINGS=(DISPATCH_POOL_SIZE_SHARED DISPATCH_POOL_SIZE_ROOMS DISPATCH_POOL_SIZE_ROOM_APPENDS DISPATCH_POOL_SIZE_COMPACTION
  DISPATCH_POOL_SIZE_EVENT_HORIZON DISPATCH_POOL_SIZE_OUTBOX DISPATCH_POOL_SIZE_TEXT_TREES DISPATCH_POOL_SIZE_LEASES)
POOL_SETTINGS_JSON="[$(printf '"%s",' "${POOL_SETTINGS[@]}")"
POOL_SETTINGS_JSON="${POOL_SETTINGS_JSON%,}]"
POOL_WORKER_ONLY=" DISPATCH_POOL_SIZE_OUTBOX DISPATCH_POOL_SIZE_TEXT_TREES "
DEPLOYMENT_LABEL=dispatch-loadtest/deployment
API_LABEL=dispatch-loadtest/api
GRACE_SECONDS_DEFAULT=35
PRESTOP_SECONDS_DEFAULT=5
MIGRATE_DEADLINE_SECONDS=$((1800 + POD_WAIT_SECONDS))
MIGRATE_DEADLINE_MIN_SECONDS=60
MIGRATE_DEADLINE_MAX_SECONDS=86400
MIGRATE_WAIT_SLACK_SECONDS=300
MIGRATE_WARM_SECONDS=1800
MIGRATE_RESULT_RE='^migrate attempt [1-9][0-9]*: ended [-0-9T:.]+Z, exit ([0-9]+)(, step ([-a-z0-9]+)( \(SQLSTATE [0-9A-Z]{5}\))?(, object-read-limit)?)?$'
MIGRATE_PASS_LINE='dispatch: filled task run starts for stored document versions'
MIGRATE_EARLIER_PASS_LINES=('dispatch: filled document_search for the documents stored before this release'
  'dispatch: filled session_titles for the events stored before this release'
  'dispatch: filled issue_last_event for the events stored before this release'
  'dispatch: filled artifact_version_counts for the artifacts stored before this release')
MIGRATE_PROBE_SECONDS=$((1200 + POD_WAIT_SECONDS))
READY_SECONDS=900
READY_PROBE_READYZ=(2 5 2)
READY_PROBE_HEALTHZ=(5 10 3)
STARTUP_PROBE_READYZ=('[curl, -fsS, http://127.0.0.1:8766/livez]' 2 2 30)
STARTUP_PROBE_HEALTHZ=('[curl, -sS, -o, /dev/null, --max-time, "8", http://127.0.0.1:8766/livez]' 10 9 180)
# shellcheck disable=SC2034 # standins.sh and prewindow.sh read it
BACKGROUND_SECONDS=3600
TREE_FILL_POLL_SECONDS=30
TREE_FILL_SLACK_SECONDS=$BACKGROUND_SECONDS
TREE_FILL_LOG_SINCE_SECONDS=600
TREE_FILL_WAIT_FILE=tree-fill-wait.json
BACKGROUND_BASE_FILE=background-base.json
WEBHOOKS_FILE=webhooks.json
ATTRIBUTION_STAGE_ROWS=120
ATTRIBUTION_PASSES_FILE=attribution-passes.json
STUB_MERGE_WINDOW_PORT=8780
STUB_MERGE_WINDOW_SAMPLE_PATH=/etc/stub-merge-window/sample.json
STUB_LEGION_PORT=8782
STUB_FILE_STORE_ACCOUNT=dispatch-copy@loadtest.invalid
PG_DISK_MIN_FREE_PCT=${LOADTEST_PG_DISK_MIN_FREE_PCT:-15}
[[ $PG_DISK_MIN_FREE_PCT =~ ^[1-9][0-9]?$ ]] ||
  { printf 'cluster.sh: LOADTEST_PG_DISK_MIN_FREE_PCT must be a whole percent from 1 to 99, not %s\n' "$PG_DISK_MIN_FREE_PCT" >&2; exit 2; }
PG_DISK_POLL_SECONDS=30
PG_DISK_STOP_SECONDS=300
PG_DISK_STOP_FINE_POLLS=20
PG_DISK_STOP_FINE_SECONDS=0.05
PG_DISK_SIZE="" PG_DISK_USED="" PG_DISK_FREE=""
PG_DISK_WATCHER="" PG_DISK_WATCH_STEP=""
REPLAY_METRICS_PORT=8766
REPLAY_SCRAPE_INTERVAL=5
REPLAY_DRAIN_SECONDS=60
REPLAY_LOG_PIDS=()
REPLAY_LOG_SEEN=" "
REPLAY_LOG_SILENT_SECONDS=3 REPLAY_LOG_QUIET_SECONDS=10 REPLAY_LOG_STOP_SECONDS=10
SERVER_LOG_READ=(/opt/loadgen/loadgen server-log-read -dir /var/run/server-log)
# The mark after a follow also ends the line that the follow was cut in, which the next follow gives whole.
# shellcheck disable=SC2016 # awk's variables
REPLAY_LOG_LINES='
/\001$/ { again = 1; next }
match($0, /^[0-9]+ [0-9]+-[0-9]+-[0-9]+T[0-9:.]+Z /) {
  second = substr($0, 1, RLENGTH - 1)
  $0 = substr($0, RLENGTH + 1)
  at = substr(second, 1, index(second, " ") - 1)
  if (again && last != "" && at + 0 <= last + 0) next
  again = 0
  last = at
  second = substr(second, length(at) + 2, 19)
  if (second > newest) { newest = second; print at, second >newest_file; close(newest_file) }
}
{ print }'
# The index swap's log of a pod, without the request lines that carry no near_copy_step: at ten times
# production's load they alone fill the disk of the Job's pod. loadgen kept-lines reads from the counts in
# their place how far the log goes and how many requests it holds, so one comes for every ten seconds of
# them at the latest, at the last one's time.
# shellcheck disable=SC2016 # awk's variables
SWAP_LOG_LINES='
function left_out() {
  if (n) { printf "time=%s level=INFO msg=\"loadtest: request lines left out\" count=%d\n", at, n; fflush() }
  n = 0
}
(index($0, " msg=\"dispatch: request\"") && !index($0, " near_copy_step=")) || (index($0, "\"message\":\"dispatch: request\"") && !index($0, "\"near_copy_step\":")) {
  match($0, /[0-9][0-9TZ:.+-]*/)
  time = substr($0, RSTART, RLENGTH)
  if (substr(time, 1, 18) != substr(at, 1, 18)) left_out()
  at = time
  n++
  next
}
{ left_out(); print; fflush() }
END { left_out() }'
REPLAY_STEP_FILES=()
REPLAY_NEIGHBOUR_PROFILE="" REPLAY_NEIGHBOUR_CONNS=""
REPLAY_GRAPHS_WARM="" REPLAY_VOID=""
REPLAY_LATE="" SHAPE_LATE='{"late": false}' SHAPE_DUMP_SNAPSHOT="" SHAPE_DUMP_DEADLINE_S=0 SHAPE_PREWARM_RATES='{}' PREWARM_STREAM_PIDS=()
SHAPE_LATE_NOTE="the shape's own prewarm wait would have started the run after the dump turned 24 hours old: the run is late, and the campaign's late-run rule decides whether its shape stops or the run moves to the next dump"
SEED_MANIFEST="" SHAPE_COPY_BUILD_START="" SHAPE_COPY_READY_AT="" SHAPE_COPY_SOURCE_KIND="" SHAPE_START_BY="" SHAPE_START_BY_S=0 SHAPE_OWN_LATE="" SHAPE_OWN_LATE_EXIT=75
GRAPH_BOUNDS=() SHAPE_PREWARM_LOG_PATTERN=""
SHAPE_WARMUP_S=0 SHAPE_CACHE_PLANNED="" SHAPE_CACHE_ON="" REPLAY_WARMUP_MIN="" REPLAY_WARMUP_END_FILE="" REPLAY_WARMUP_FROM="" SCRATCH_SETTINGS=null SCRATCH_FLAGS=null SCRATCH_TRACK_IO=null
REPLAY_BASE_BUILD="" REPLAY_COPY_SOURCE="" REPLAY_NO_WORKER=""
SHAPE_BASE_BUILD_NOTE="the base's build has no meaning-vector reach, prewarm or degraded mark"
REPLAY_START_S=0 REPLAY_LOAD_S=0 REPLAY_WINDOW_START_S=0 REPLAY_WINDOW_END_S=0 REPLAY_STARTED_AT="" REPLAY_RUNS="" REPLAY_WINDOW_POLL_SECONDS=10
PREWARM_STEP="" PREWARM_AT=0 PREWARM_REQUESTED_AT="" PREWARM_ACCEPTING_AT="" PREWARM_READY_AT="" PREWARM_STEPS_JSON='[]' PREWARM_SET=""
PREWARM_YIELD_AT="" PREWARM_FIX_ROOM_AT="" PREWARM_CUT_WHY="" PREWARM_WRC=""
declare -A PREWARM_KIND=() PREWARM_SETTING=() PREWARM_ITEM=() HEADROOM_MIX=()
SHAPE_PAST_60="" SHAPE_PAST_60_SIZE_SECONDS=0 SHAPE_SCOPE_BYTES=0 SHAPE_PAST_60_LIFE_END=0 SHAPE_PAST_60_DURATION=""
SHAPE_PAST_60_ENDED="" SHAPE_PAST_60_AT="" SHAPE_PAST_60_WRC=null REPLAY_WINDOW_END_FILE=""
SHAPE_PAUSE_SKIP_WHY="the measured step replayed nothing (void or late), so the run hosts no recall check"
SHAPE_PAUSE_MAX_SECONDS=0 SHAPE_PAUSE=null SHAPE_PAUSE_POLL_SECONDS=10 SHAPE_HUB_CLAIM=null SHAPE_SCHEDULE=null
declare -A REPLAY_POD_DEPLOYMENT=() REPLAY_POD_ADDRESS=()
REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
declare -A PG_LOG_FROM=()
PG_LOG_FILE=/private-log/postgres.log
SQL_PROXY=null
SQL_PROXY_ADDRESS=127.0.0.1:5432
SQL_PROXY_DSN=("DSN_HOST=${SQL_PROXY_ADDRESS%:*}" "DSN_PORT=${SQL_PROXY_ADDRESS#*:}" DSN_SSLMODE=disable)
SQL_PROXY_CPU_DEFAULT=12 SQL_PROXY_DRIVER_CPU_DEFAULT=16 SQL_PROXY_MEMORY_DEFAULT=4Gi
MANIFEST_OVERRIDES=()
REPORT_NOTES=()
MIGRATE_CARRIES=false PROBE_SETTINGS=null PROBE_VALUES=() MIGRATE_JOB=null MIGRATE_ERROR="" MIGRATE_CLASS="" ROLLOUT_WATCHER=""
REPLAY_MANIFEST=""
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
DRIVE_JOB=${P}drive
DRIVE_PROJECT=LGD
DRIVE_DEADLINE_SLACK_SECONDS=1800
DRIVE_BESIDE_WARMUP=5m
DRIVE_BESIDE_EXTRA_SECONDS=600
DRIVE_HOLD_MARGIN_SECONDS=900
DRIVE_STOP_GRACE_SECONDS=300
DRIVE_POLL_SECONDS=10
DRIVE_STOP_POLL_SECONDS=1
GCP_PROJECT_URL=http://metadata.google.internal/computeMetadata/v1/project/project-id
DRIVE_MARKERS=""
DRIVE_HANDOVER=""
NATS_DOWN=""
NOTIFICATION_COUNTER=""
ROLL_HOLDS=""
NATS_DOWN_SLACK_SECONDS=300
NOTIFICATION_CHANNELS=(dispatch_doc_awareness)
NOTIFICATION_COUNT_MARKER=loadtest_notification_count
NOTIFICATION_COUNT_MAX_SECONDS=600
DRIVE_DIR="" DRIVE_POD="" DRIVE_ENDS_AT="" DRIVE_SAMPLER="" DRIVE_RC="" DRIVE_TERMED="" DRIVE_ROWS="" DRIVE_READING=""
OPEN_DOCS="" OPEN_DOCS_GCP="" OPEN_DOCS_PROJECT="" OPEN_DOCS_SECONDS=""
END_RUN_POLL_SECONDS=60 END_RUN_LEADER_SECONDS=900 END_RUN_SPARE_SECONDS=1800
COPY_KINDS=pods,services,deployments,statefulsets,replicasets,jobs,persistentvolumeclaims,configmaps,secrets
DELETE_KINDS=deployments,statefulsets,pods,services,persistentvolumeclaims,configmaps,secrets
SSA=(apply --server-side --force-conflicts --field-manager=dispatch-loadtest -f -)
NATS_BOX_POD=""
TRANSIENT_RE='^(Error from server: error dialing backend: |The connection to the server .* was refused|Unable to connect to the server: |error: .*(connect: connection refused|connection reset by peer))'
TRANSIENT_RETRY_SECONDS=5
COPY_EXEC_SECONDS=300
# A checkpoint after the multiply of a tenfold copy writes tens of GB at the claim's rate.
PG_MAINTENANCE_SECONDS=3600
# The judge's input reads every line of a step's logs, 30 million where a warm-up lasts 2 hours.
STEP_FILES_SECONDS=3600
FILES_SAVE_SECONDS=120 FILES_SAVE_BYTES=16777216 JOB_LOG_FRAMES=job-files.txt
# shellcheck disable=SC2016 # jq's variables
ONE_DOCUMENT_JQ='def one($name): if length == 1 then .[0] else error("\($name) is lost: \(length) JSON documents, not one") end;'
# kubectl exec ends with 0 where its connection drops: client-go reads an error stream that ends empty
# as success. So each step of copy_exec, but one given -t "", runs in its container apart from the
# exec that starts it, with its output and its exit status in files there, and later execs look at them.
EXEC_LOOK_SECONDS=5 EXEC_REFUSALS=10 EXEC_READ_SECONDS=1800 PG_LOG_READ_SECONDS=900
# shellcheck disable=SC2016 # expanded by the container's sh
EXEC_START_SCRIPT='id=$1 bytes=$2 mask=$(umask); shift 2; umask 077
for d in /work /tmp /dev/shm; do [ ! -w "$d" ] || break; done
d=$d/loadtest-exec-$id i=0
if mkdir "$d" 2>/dev/null; then
  cat >"$d/in"
  [ "$(wc -c <"$d/in")" -eq "$bytes" ] || { rm -rf "$d"; exit 1; }
  apart=$(command -v setsid) || apart=""
  exec 3<"$d/in"
  rm -f "$d/in"
  $apart sh -c '\''d=$1; umask "$2"; shift 2; "$@"; echo "$?" >"$d/rc.new"; mv "$d/rc.new" "$d/rc"'\'' sh "$d" "$mask" "$@" <&3 3<&- >"$d/out" 2>"$d/err" &
  exec 3<&-
  set -- "$!" $(cat "/proc/$!/stat" 2>/dev/null)
  echo "$1 ${23:-}" >"$d/pid.new"; mv "$d/pid.new" "$d/pid"
fi
while [ ! -f "$d/pid" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
[ ! -f "$d/pid" ] || echo "$d"'
# shellcheck disable=SC2016 # expanded by the container's sh
EXEC_LOOK_SCRIPT='d=$2
ended() { [ ! -s "$d/rc" ] || { echo "ended $(cat "$d/rc") $(($(wc -c <"$d/out"))) $(($(wc -c <"$d/err")))"; exit 0; }; }
case $1 in
look)
  ended
  read -r pid start <"$d/pid"
  set -- $(cat "/proc/$pid/stat" 2>/dev/null)
  if [ ! -f "$d/rc" ] && [ -n "$start" ] && [ "${3:-Z}" != Z ] && [ "${22:-}" = "$start" ]; then echo runs; exit 0; fi
  ended
  echo gone
  ;;
read) cat "$d/$3" ;;
left) echo "pid and start: $(cat "$d/pid")"; ls -ln "$d"; df -Pk "$d" ;;
stop) read -r pid _ <"$d/pid"; kill -s TERM -- "-$pid" 2>/dev/null || kill -s TERM "$pid" ;;
remove) rm -rf "$d" ;;
esac'

utc_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
utc_ms() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }

utc_now_ns() { date -u +%Y-%m-%dT%H:%M:%S.%NZ; }

now() { printf %s "$EPOCHSECONDS"; }

timer_now() { NOW=$EPOCHSECONDS; }

kube() { timeout 300 kubectl -n "$NS" "$@"; }
kube_for() {
  local seconds=$1
  shift
  timeout "$seconds" kubectl -n "$NS" "$@"
}

kube_read() {
  local dir rc try
  dir=$(mktemp -d "${TMPDIR:-/tmp}/cluster-read.XXXXXX") || return 1
  for try in 1 2; do
    rc=0
    kube "$@" >"$dir/out" 2>"$dir/err" || rc=$?
    if ((rc == 0 || try == 2)) || ! grep -qE -- "$TRANSIENT_RE" "$dir/err"; then break; fi
    note "kubectl $1 failed on a transient API server error ($(grep -m1 -E -- "$TRANSIENT_RE" "$dir/err")); retrying once in $TRANSIENT_RETRY_SECONDS s"
    sleep "$TRANSIENT_RETRY_SECONDS"
  done
  [ ! -s "$dir/out" ] || cat -- "$dir/out"
  [ ! -s "$dir/err" ] || cat -- "$dir/err" >&2
  rm -rf -- "$dir"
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
    version_image) re='^[a-z0-9.-]+\.[a-z]+(:[0-9]+)?/[a-z0-9._/-]+:[0-9][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}$' ;;
    sql_connection) re='^[a-z][-a-z0-9]{4,28}[a-z0-9]:[a-z]+(-[a-z]+)+[0-9]+:[a-z][-a-z0-9]*$' ;;
    hex) re='^[0-9a-f]{32,128}$' ;;
    issuer) [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ && $2 == "http://${P}oidc-issuer.$NS.svc:8080" ]]; return ;;
    b64url256) re='^[A-Za-z0-9_-]{43}$' ;;
    vapid_key) re='^[A-Za-z0-9_-]{43}$' ;;
    jwt) re='^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$' ;;
    cpu) re='^[1-9][0-9]?$' ;;
    memory) re='^[1-9][0-9]{0,2}Gi$' ;;
    volume) re='^[1-9][0-9]{0,3}Gi$' ;;
    tier) re='^db-custom-[1-9][0-9]*-[1-9][0-9]*$' ;;
    pg_setting) re='^(0|[1-9][0-9]*(kB|MB|GB)?|lz4)$' ;;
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
    gcpname) re='^[a-z0-9][-a-z0-9]*$' ;;
    secret_key) re='^[-._A-Za-z0-9]+$' ;;
    ip) re='^[0-9A-Fa-f:.]+$' ;;
    dsn_host) re='^[a-z0-9][-a-z0-9.:]*$' ;;
    port) re='^[1-9][0-9]{0,4}$' ;;
    sslmode) re='^(disable|require)$' ;;
    dbname) re='^[a-z_][a-z0-9_]*$' ;;
    bucket) re='^[a-z0-9][-a-z0-9_.]{1,220}[a-z0-9]$' ;;
    dump_prefix) re='^[A-Za-z0-9._:-]+(/[A-Za-z0-9._:-]+)*/?$' ;;
    restore_deadline) re='^[1-9][0-9]{0,6}$' ;;
    gib) re='^[1-9][0-9]{0,5}(\.[0-9]+)?$' ;;
    count) re='^[1-9][0-9]{0,11}$' ;;
    scratch_args) re='^\["[a-z]+"(,"[A-Za-z0-9_.:=/+,-]+")*\]$' ;;
    command) re='^[-/A-Za-z0-9._]+(, [-/A-Za-z0-9._]+)*$' ;;
    log_run) re='^i[0-9]{4}-[0-9]{1,6}$' ;;
    env_name) re='^[A-Za-z_][A-Za-z0-9_]*$' ;;
    recall_exec) re='^(/work/check/recall\.test|bash /etc/recall/[-._A-Za-z0-9]+)$' ;;
    abs_path) [[ $2 =~ ^/[A-Za-z0-9_./-]+$ && $2 != *'/../'* && $2 != */.. ]]; return ;;
    sha256) re='^[0-9a-f]{64}$' ;;
    secret_version) re='^projects/[a-z0-9][-a-z0-9.:]*/secrets/[A-Za-z0-9_-]{1,255}/versions/[1-9][0-9]*$' ;;
    goarch) re='^(amd64|arm64)$' ;;
    probe_command) re='^\[curl(, (-[-A-Za-z]+|"[0-9]+"|/dev/null|http://127\.0\.0\.1:8766/livez))+\]$' ;;
    dispatch_memory) re='^([1-9]|[1-8][0-9]|9[0-6])Gi$' ;;
    drive_deadline) re='^[1-9][0-9]{0,6}$' ;;
    multiple) re='^([1-9][0-9]?|100)$' ;;
    project) re="^$PROJECT_KEY_PATTERN\$" ;;
    gcp_project) re='^[a-z][-a-z0-9]{4,28}[a-z0-9]$' ;;
    latency) re='^(sample|0)$' ;;
    repos) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)*$' ;;
    app_client_id) re='^Iv1\.[0-9a-f]{16}$' ;;
    pem_b64) re='^[A-Za-z0-9+/]{100,}={0,2}$' ;;
    dispatch_cpu) re='^([1-9][0-9]?|[1-9][0-9]{2,4}m)$' ;;
    replicas) re='^(0|[1-9][0-9]?)$' ;;
    roles) re='^(api,rooms|worker)$' ;;
    api_flag) re='^(true|false)$' ;;
    pool_size) re='^[1-9][0-9]{0,4}$' ;;
    service_account) re='^system:serviceaccount:[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?:[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$' ;;
    lane_window) re='^([1-9][0-9]{0,2}|1000)$' ;;
    step_on) re='^on$' ;;
    off) re='^off$' ;;
    one) re='^1$' ;;
    ready_path) re='^/(healthz|readyz)$' ;;
    seconds) re='^(0|[1-9][0-9]{0,3})$' ;;
    migrate_deadline) re='^[1-9][0-9]{1,4}$' ;;
    embed_latency) re='^[1-9][0-9]{0,4}(ms|s)$' ;;
    answer_time) [[ $2 == "-sample=$STUB_MERGE_WINDOW_SAMPLE_PATH" || $2 =~ ^-latency=[1-9][0-9]{0,4}(ms|s)$ ]]; return ;;
    words) re='^[^[:space:]"\\|&[:cntrl:]][^"\\|&[:cntrl:]]{0,199}$' ;;
    worker_url) [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ && $2 == "http://${P}stub-merge-window.$NS.svc:$STUB_MERGE_WINDOW_PORT" ]]; return ;;
    bot_modes) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=(off|print|stage|drain|land)(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=(off|print|stage|drain|land))*$' ;;
    bot_sizes) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=[1-9][0-9]{0,9}(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=[1-9][0-9]{0,9})*$' ;;
    cancels) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_][A-Za-z0-9_.-]*\.ya?ml(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_][A-Za-z0-9_.-]*\.ya?ml)*$' ;;
    legion_urls)
      [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || return 1
      re="^[A-Z][A-Z0-9]{1,9}=http://${P}stub-legion\\.$NS\\.svc:$STUB_LEGION_PORT(,[A-Z][A-Z0-9]{1,9}=http://${P}stub-legion\\.$NS\\.svc:$STUB_LEGION_PORT)*\$"
      ;;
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

replay_warmup_seconds() { duration_seconds "${OPT[warmup]:-${REPLAY_WARMUP_SECONDS}s}"; }

replay_warmup_over() { echo $(($(replay_warmup_seconds) - REPLAY_WARMUP_SECONDS)); }

replay_reserve_seconds() {
  local lists=$REPLAY_LISTS_SECONDS
  [ -z "${OPT[background-multiple]:-}" ] || lists=$((2 * lists))
  echo $((lists + $(duration_seconds "$1") + $(replay_warmup_over)))
}

positive_number() {
  awk -v n="$1" 'BEGIN { exit !(n ~ /^[0-9]+(\.[0-9]+)?$/ && n > 0) }'
}


declare -A OPT=()
POS=()

MIX_CHANGES=()
DB_READINGS=()
DB_READING_ARGS=()

parse() {
  local vflags=" $1 " bflags=" $2 " flag
  shift 2
  [[ $vflags != *" public-projects "* ]] || vflags+="accept-private-projects accept-private-reason accept-scrub-rules "
  OPT=() POS=() REPORT_NOTES=() MIX_CHANGES=() DB_READINGS=()
  while [ $# -gt 0 ]; do
    case $1 in
      --*)
        flag=${1#--}
        if [ "$flag" = report-note ] && [[ $vflags == *" $flag "* ]]; then
          [ $# -ge 2 ] || die "$CMD: --$flag needs a value"
          [[ -n ${2//[[:space:]]/} && $2 != *[$'\r\n']* ]] || die "$CMD: --$flag '$2' is not one line of text"
          REPORT_NOTES+=("$2")
          shift 2
        elif [ "$flag" = mix-change ] && [[ $vflags == *" $flag "* ]]; then
          [ $# -ge 2 ] || die "$CMD: --$flag needs a value"
          MIX_CHANGES+=("$2")
          shift 2
        elif [ "$flag" = db-reading ] && [[ $vflags == *" $flag "* ]]; then
          [ $# -ge 2 ] || die "$CMD: --$flag needs a value"
          DB_READINGS+=("$2")
          shift 2
        elif [[ $vflags == *" $flag "* ]]; then
          [ $# -ge 2 ] || die "$CMD: --$flag needs a value"
          [ -z "${OPT[$flag]+set}" ] || die "$CMD: --$flag is given twice"
          OPT[$flag]=$2
          shift 2
        elif [[ $bflags == *" $flag "* ]]; then
          OPT[$flag]=1
          shift
        else
          die "$CMD takes no ${1%%=*} (see cluster.sh --help)"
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
  for flag in mix phase-mix; do
    [[ ${OPT[$flag]:-} != *.gz ]] || OPT[$flag]=$(load_file_unpack "$flag" "${OPT[$flag]}") || exit 1
  done
  local deadline=${OPT[migrate-deadline]:-}
  [ -z "$deadline" ] || { [[ $deadline =~ ^[1-9][0-9]{1,4}$ ]] && ((deadline >= MIGRATE_DEADLINE_MIN_SECONDS && deadline <= MIGRATE_DEADLINE_MAX_SECONDS)); } ||
    die "$CMD: --migrate-deadline '$deadline' is not a whole number of seconds from $MIGRATE_DEADLINE_MIN_SECONDS to $MIGRATE_DEADLINE_MAX_SECONDS: the activeDeadlineSeconds of the migrate Job and the rank Job"
  [[ ${OPT[unindexed-documents]-0} =~ ^(0|[1-9][0-9]{0,8})$ ]] ||
    die "$CMD: --unindexed-documents '${OPT[unindexed-documents]}' is not a whole number, 0 or more: how many of the copy's documents no server can ever index"
  [[ -z ${OPT[accept-scrub-rules]+set} || ${OPT[accept-scrub-rules]} =~ ^[0-9a-f]{64}$ ]] ||
    die "$CMD: --accept-scrub-rules takes the whole digest, 64 lower-case hexadecimal characters"
  accept_private_check
}

positional() {
  local words=${POS[*]:-none}
  [ -z "${OPT[private-projects]+set}${OPT[accept-private-projects]+set}" ] || words="not printed"
  [ ${#POS[@]} -eq "$1" ] || die "$CMD takes $2 (got ${#POS[@]} arguments: $words)"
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
  if [ -n "$IN_CLUSTER" ]; then
    if [ -z "$digest" ]; then
      note "image '$ref' names no digest: in-cluster mode reaches no registry, so give it as registry/repository@sha256:<digest>"
      return 1
    fi
    printf '%s/%s@%s\n' "$registry" "$repo" "$digest"
    return 0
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

commit_image() {
  local commit=$1 image status=0
  image=$(resolve_image "$ENVOY_IMAGE_REPO:$commit") || status=$?
  [ "$status" -eq 0 ] || [ "$status" -eq 3 ] ||
    die "could not read the production image for $commit"
  if [ "$status" -eq 3 ]; then
    status=0
    image=$(resolve_image "$ENVOY_IMAGE_REPO:test-$commit") || status=$?
    [ "$status" -eq 0 ] || [ "$status" -eq 3 ] ||
      die "could not read the candidate image for $commit"
  fi
  [ "$status" -eq 0 ] || return 3
  printf '%s\n' "$image"
}

image_for_commit() {
  local commit=$1 image c i status=0
  if [ -n "${INCLUSTER_IMAGES[$commit]:-}" ]; then
    printf '%s\n' "${INCLUSTER_IMAGES[$commit]}"
    return 0
  fi
  [ -z "$IN_CLUSTER" ] ||
    die "in-cluster mode has no GitHub credential to walk to an image of $commit: pass its image by digest (--dispatch-image for up, --fleet-image $commit=<ref@sha256> for replay-mix --fleet, --to-image for a rollout)"
  image=$(commit_image "$commit") || status=$?
  case $status in
    0)
      printf '%s\n' "$image"
      return 0
      ;;
    3) ;;
    *) exit 1 ;;
  esac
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

production_file() {
  gh api "repos/$PRODUCTION_REPO/contents/$1?ref=main" -H 'Accept: application/vnd.github.raw' ||
    die "gh api could not read $1 on $PRODUCTION_REPO main"
}


declare -A PLACEHOLDER_KIND=(
  [NAMESPACE]=namespace [RUN_ID]=run [STORAGE_CLASS]=storage_class [OIDC_ISSUER]=issuer
  [ENVOY_IMAGE]=image [LOADGEN_IMAGE]=image [LOG_RUN]=log_run [LISTENER_IMAGE]=image [PG_IMAGE]=image [PG_EXTENSIONS_IMAGE]=image [SOCAT_IMAGE]=image [RUNNER_IMAGE]=image [NATS_IMAGE]=image
  [PG_TIER]=tier [PG_CPU]=cpu [PG_MEMORY]=memory [PG_VOLUME]=volume [PG_LOG_VOLUME]=volume [PG_DATA_SNAPSHOT]=pod [NATS_CLAIM]=volume
  [PG_MAX_CONNECTIONS]=pg_setting [PG_SHARED_BUFFERS]=pg_setting [PG_EFFECTIVE_CACHE_SIZE]=pg_setting
  [PG_WORK_MEM]=pg_setting [PG_MAINTENANCE_WORK_MEM]=pg_setting
  [PG_MAX_LOCKS_PER_TRANSACTION]=pg_setting [PG_MAX_WORKER_PROCESSES]=pg_setting [PG_MAX_PARALLEL_WORKERS]=pg_setting
  [PG_MAX_PARALLEL_WORKERS_PER_GATHER]=pg_setting [PG_MAX_PARALLEL_MAINTENANCE_WORKERS]=pg_setting
  [PG_WAL_COMPRESSION]=pg_setting [PG_MEMTABLE_PAGES_THRESHOLD]=pg_setting
  [PG_PASSWORD]=hex [DISPATCH_TOKEN]=hex [LISTENER_TOKEN]=hex [SIGNING_KEY]=hex [PUSH_VAPID_KEY]=vapid_key [ACCOUNT_JWT]=jwt
  [OIDC_KEY_ID]=b64url256 [OIDC_KEY_X]=b64url256 [OIDC_KEY_Y]=b64url256
  [DSN_HOST]=dsn_host [DSN_PORT]=port [DSN_LOGIN_SECRET]=pod [DSN_SSLMODE]=sslmode [DSN_INSTANCE]=pod
  [DSN_DBNAME]=dbname [DATABASE_URL_KEY]=secret_key [PG_COMPUTE_CLASS]=label_value
  [RUNNER_CPU]=cpu [RUNNER_MEMORY]=memory [RUNNER_COMPUTE_CLASS]=label_value
  [RESTORE_SERVICE_ACCOUNT]=pod [RESTORE_DEADLINE]=restore_deadline [RUNNER_DEADLINE]=restore_deadline [DUMP_BUCKET]=bucket [DUMP_CLAIM]=pod [DUMP_PREFIX]=dump_prefix
  [GOOGLE_API_ADDRESS]=ip
  [RESTORE_WORK]=volume [RESTORE_EPHEMERAL]=volume
  [SCRATCH_SQL_JOB]=pod [SCRATCH_SQL_RUN]=label_value [SCRATCH_SQL_IMAGE]=image [SCRATCH_SQL_ARGS]=scratch_args
  [SCRATCH_SQL_DEADLINE]=restore_deadline [SCRATCH_SQL_WAIT]=restore_deadline [SCRATCH_SQL_CONFIGMAP]=pod [SCRATCH_SQL_KEY]=secret_key
  [CATALOG_JOB]=pod [CATALOG_IMAGE]=image [CATALOG_DEADLINE]=restore_deadline
  [RECALL_JOB]=pod [RECALL_IMAGE]=image [RECALL_DEADLINE]=restore_deadline [RECALL_CONFIGMAP]=pod
  [RECALL_DSN_ENV]=env_name [RECALL_COPY_WAIT]=seconds [RECALL_EXEC]=recall_exec
  [RECALL_RUN]=pod [RECALL_CLAIM]=pod [RECALL_CLAIM_SIZE]=volume [RECALL_STORAGE_CLASS]=storage_class
  [RECALL_SOURCE_CONFIGMAP]=pod [RECALL_STAGE]=abs_path [RECALL_SOURCE]=abs_path [RECALL_GOARCH]=goarch
  [RECALL_CONTENT_VERSION]=sha256 [RECALL_FILE_VERSION]=sha256 [RECALL_BINARY_SHA]=sha256 [RECALL_HEAD]=commit [RECALL_MAIN]=commit
  [DISPATCH_NAME]=pod [DISPATCH_ROLE]=pod [DISPATCH_BUILD]=label_value [DISPATCH_COMMAND]=command
  [DISPATCH_MEMORY]=dispatch_memory [DRIVE_DEADLINE]=drive_deadline
  [LISTENER_CPU]=dispatch_cpu [LISTENER_MEMORY]=dispatch_memory [LISTENER_COMPUTE_CLASS]=label_value [DISPATCH_LISTENER_CPU]=dispatch_cpu [DISPATCH_LISTENER_MEMORY]=dispatch_memory
  [GITHUB_FAKE_IMAGE]=image [GITHUB_FAKE_LATENCY]=latency [GITHUB_FAKE_REPOS]=repos
  [GITHUB_APP_CLIENT_ID]=app_client_id [GITHUB_APP_PEM_B64]=pem_b64
  [DISPATCH_SERVICE]=pod [DISPATCH_API]=api_flag [DISPATCH_ROLES]=roles [DISPATCH_CPU]=dispatch_cpu
  [DISPATCH_REPLICAS]=replicas [DISPATCH_MIGRATE_STEP]=step_on [DISPATCH_OUTBOX_LANE_WINDOW]=lane_window [DISPATCH_ACCESS_ACCOUNTS]=service_account [DISPATCH_VERSION_PASS]=off [READY_PATH]=ready_path
  [READY_DELAY]=seconds [READY_PERIOD]=seconds [READY_TIMEOUT]=seconds [DISPATCH_LISTENER_REPLICAS]=replicas
  [STARTUP_COMMAND]=probe_command [STARTUP_PERIOD]=seconds [STARTUP_TIMEOUT]=seconds [STARTUP_FAILURES]=seconds
  [GRACE_SECONDS]=seconds [PRESTOP_SECONDS]=seconds [MIGRATE_NAME]=pod [MIGRATE_DEADLINE]=migrate_deadline
  [STUB_EMBED_KEY]=hex [STUB_MERGE_WINDOW_ANSWER_TIME]=answer_time [STUB_MERGE_WINDOW_NO_RECORD]=words [STUB_CHAT_KEY]=hex [STUB_BROKER_KEY]=hex [GITHUB_WEBHOOK_SECRET]=hex
  [MERGE_WINDOW_REPOS]=repos [MERGE_WINDOW_WORKER_URL]=worker_url [MERGE_BOT_MODES]=bot_modes [MERGE_BOT_GROUP_SIZES]=bot_sizes
  [SIGN_IN_CLIENT_SECRET]=hex [SIGN_IN_ISSUER_IP]=ip [FILE_STORE_IP]=ip
  [STUB_EMBED_HOST]=dsn_host [STUB_EMBED_ALIAS]=pod [STUB_EMBED_DEPLOYMENT]=label_value [STUB_EMBED_IP]=ip
  [MERGE_GROUP_CANCELS]=cancels [CANCEL_APP_CLIENT_ID]=app_client_id [CANCEL_APP_PEM_B64]=pem_b64
  [LEGION_STATE_TOKEN_URLS]=legion_urls
  [ENVOY_SERVICE]=pod
  [SQL_PROXY_IMAGE]=version_image [SQL_PROXY_SERVICE_ACCOUNT]=pod [SQL_PROXY_ADMIN_ADDRESS]=ip [SQL_PROXY_CONNECTION]=sql_connection
  [SQL_PROXY_CPU]=cpu [SQL_PROXY_MEMORY]=memory
)
for setting in "${POOL_SETTINGS[@]}"; do PLACEHOLDER_KIND[$setting]=pool_size; done
unset setting

LABEL_PLACEHOLDERS=" DISPATCH_BUILD PG_COMPUTE_CLASS RUNNER_COMPUTE_CLASS LISTENER_COMPUTE_CLASS SCRATCH_SQL_RUN "
OPTIONAL_PLACEHOLDERS=" PG_DATA_SNAPSHOT DISPATCH_ROLES DISPATCH_MIGRATE_STEP DISPATCH_OUTBOX_LANE_WINDOW DISPATCH_ACCESS_ACCOUNTS DISPATCH_VERSION_PASS ${POOL_SETTINGS[*]} MERGE_WINDOW_REPOS MERGE_WINDOW_WORKER_URL MERGE_BOT_MODES MERGE_BOT_GROUP_SIZES MERGE_GROUP_CANCELS STUB_MERGE_WINDOW_NO_RECORD "
OPTIONAL_PLACEHOLDERS+="LEGION_STATE_TOKEN_URLS RECALL_STORAGE_CLASS "
NATS_IMAGE_LINE='^\([[:blank:]]*image: \)[^ ]*/library/nats@sha256:[0-9a-f]\{64\}$'

manifest_markers_ok() {
  awk '
    /^[[:space:]]*# @(incluster|cloudsql|githubfake|stubembed|dump|dumpclaim|sealed|graphqlcosts|nographqlcosts|sqlproxy|pglarge|pgalone|listenerclass)$/ { if (open) exit 1; open = 1; next }
    /^[[:space:]]*# @end$/ { if (!open) exit 1; open = 0; next }
    END { if (open) exit 1 }' "$1"
}

BILLING_LABEL_MARKER='^\([[:blank:]]*\)[-A-Za-z0-9_./]\{1,\}: __OMP_SESSION__$'

render_manifest() {
  local file=$1 kv key value kind script="" out left="" mode=incluster fake_latency="" embed="" graphql_costs="" values v
  local billing_key="" session=""
  shift
  if [ -f "${STATE:-}" ]; then
    values=$(jq -r '(.database // "incluster"), (if .github_fake then .github_fake.latency else "" end),
      (if .stub_embed then .stub_embed | tojson else "" end),
      (.github_fake.graphql_costs.sha256 // "")' "$STATE") ||
      die "render: reading the run's database, GitHub fake and stub embedder from state.json failed"
    mapfile -t v <<<"$values"
    mode=${v[0]} fake_latency=${v[1]:-} embed=${v[2]:-} graphql_costs=${v[3]:-}
  fi
  manifest_markers_ok "$file" || die "render: $file holds a # @incluster/# @cloudsql/# @githubfake/# @stubembed/# @dump/# @dumpclaim/# @sealed/# @graphqlcosts/# @nographqlcosts/# @sqlproxy/# @pglarge/# @pgalone/# @listenerclass marker left unclosed or an # @end with no open block"
  if [ "$mode" = cloudsql ]; then
    script+='/^[[:space:]]*# @incluster$/,/^[[:space:]]*# @end$/d'$'\n'
  else
    script+='/^[[:space:]]*# @cloudsql$/,/^[[:space:]]*# @end$/d'$'\n'
  fi
  [ -n "$fake_latency" ] && [ -z "$RENDER_WITHOUT_GITHUB_FAKE" ] || script+='/^[[:space:]]*# @githubfake$/,/^[[:space:]]*# @end$/d'$'\n'
  [ -n "$embed" ] || script+='/^[[:space:]]*# @stubembed$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " == *" SQL_PROXY_CONNECTION="* ]] || script+='/^[[:space:]]*# @sqlproxy$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " == *" PG_MAX_LOCKS_PER_TRANSACTION="* ]] || script+='/^[[:space:]]*# @pglarge$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " =~ \ PG_COMPUTE_CLASS=[^\ ]+-large\  ]] || script+='/^[[:space:]]*# @pgalone$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " =~ \ LISTENER_COMPUTE_CLASS=[^\ ] ]] || script+='/^[[:space:]]*# @listenerclass$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " == *" DUMP_BUCKET="* ]] || script+='/^[[:space:]]*# @dump$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " == *" DUMP_CLAIM="* ]] || script+='/^[[:space:]]*# @dumpclaim$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " == *" GOOGLE_API_ADDRESS="* ]] || script+='/^[[:space:]]*# @sealed$/,/^[[:space:]]*# @end$/d'$'\n'
  if [ -n "$graphql_costs" ]; then
    script+='/^[[:space:]]*# @nographqlcosts$/,/^[[:space:]]*# @end$/d'$'\n'
  else
    script+='/^[[:space:]]*# @graphqlcosts$/,/^[[:space:]]*# @end$/d'$'\n'
  fi
  script+='/^[[:space:]]*# @\(incluster\|cloudsql\|githubfake\|stubembed\|dump\|dumpclaim\|sealed\|graphqlcosts\|nographqlcosts\|sqlproxy\|pglarge\|pgalone\|listenerclass\|end\)$/d'$'\n'
  for kv in "$@"; do
    key=${kv%%=*} value=${kv#*=}
    case $key in
      BILLING_LABEL_KEY) billing_key=$value; continue ;;
      OMP_SESSION) session=$value; continue ;;
    esac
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
    [ "$key" != NATS_IMAGE ] || script+="s|$NATS_IMAGE_LINE|\\1$value|"$'\n'
  done
  [[ -z $session ]] || valid label_value "$session" ||
    die "render: OMP_SESSION value '$session' is not a valid label_value"
  if [[ -n $billing_key ]]; then
    valid billing_label_key "$billing_key" || die "render: '$billing_key' is not an available Kubernetes billing label key"
    [[ -n $session ]] || die "render: billing label '$billing_key' requires a session"
    script+="s|$BILLING_LABEL_MARKER|\\1\"$billing_key\": \"$session\"|"$'\n'
  else
    script+="\\|$BILLING_LABEL_MARKER|d"$'\n'
  fi
  script+="s|__P__|${P}|g"$'\n'
  out=$(sed -f - "$file" <<<"$script") || die "render: filling $file's placeholders failed"
  [[ $out != *__[A-Z]*__* ]] || left=$(grep -o '__[A-Z][A-Z0-9_]*__' <<<"$out" | sort -u | tr '\n' ' ' || true)
  [ -z "$left" ] || [ -n "${RENDER_REQUESTS:-}" ] || die "render: $file still holds ${left% } once filled"
  printf '%s\n' "$out"
}

# shellcheck disable=SC2016 # $cpu and $memory are jq's variables
DEPLOYMENTS_JQ='def deployments: . as $s | (.deployments // [{name: "dispatch", roles: ["all"], replicas: 1, cpu: $cpu, pools: {}}])
    | map(.memory //= ($s.dispatch_memory // $memory));
  def serves_api: (.roles | index("api") != null or . == ["all"]);
  def dispatch_values: "DISPATCH_NAME=\(.name)", "DISPATCH_API=\(serves_api)", "DISPATCH_ROLES=\(if .roles == ["all"] then "" else .roles | join(",") end)",
    "DISPATCH_CPU=\(.cpu)", "DISPATCH_MEMORY=\(.memory)", (.pools as $p | $pools[] | "\(.)=\($p[.] // "")");'

deployments_jq() {
  local filter=$1
  shift
  jq -r --arg cpu "$DISPATCH_CPU_DEFAULT" --arg memory "$DISPATCH_MEMORY_DEFAULT" --argjson pools "$POOL_SETTINGS_JSON" "$@" \
    "$DEPLOYMENTS_JQ $filter" "$STATE"
}

probe_values() {
  local ready=("${READY_PROBE_HEALTHZ[@]}") startup=("${STARTUP_PROBE_HEALTHZ[@]}")
  [ "$1" != /readyz ] || ready=("${READY_PROBE_READYZ[@]}") startup=("${STARTUP_PROBE_READYZ[@]}")
  printf '%s\n' "READY_PATH=$1" "READY_DELAY=${ready[0]}" "READY_PERIOD=${ready[1]}" "READY_TIMEOUT=${ready[2]}" \
    "STARTUP_COMMAND=${startup[0]}" "STARTUP_PERIOD=${startup[1]}" "STARTUP_TIMEOUT=${startup[2]}" "STARTUP_FAILURES=${startup[3]}"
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

listed_values() {
  # shellcheck disable=SC2016 # $table and $listed are jq's variables
  jq -r --argjson table "$1" '($table // []) as $listed
    | "DISPATCH_ACCESS_ACCOUNTS=\(if .access_accounts == true and ($listed | index("DISPATCH_ACCESS_ACCOUNTS")) != null
        then "system:serviceaccount:\(.namespace):loadgen-replay" else "" end)",
      "DISPATCH_VERSION_PASS=\(if ($listed | index("DISPATCH_VERSION_PASS")) != null then "off" else "" end)"' "$STATE"
}

manifest_values() {
  local ready_path billing_key settings
  billing_key=$(run_billing_label_key) || return 1
  ready_path=$(state 'if .migrate_step == true then "/readyz" else "/healthz" end') || return 1
  probe_values "$ready_path"
  settings=$(state '.settings_table | tojson') && listed_values "$settings" || return 1
  # shellcheck disable=SC2016 # $grace, $prestop and $billing_key are jq's variables
  deployments_jq '"NAMESPACE=\(.namespace)", "RUN_ID=\(.run)", "STORAGE_CLASS=\(.storage_class)", "OIDC_ISSUER=\(.oidc_issuer)",
    (deployments[0] | dispatch_values), "DISPATCH_SERVICE=\($p)dispatch", "DISPATCH_ROLE=dispatch", "DISPATCH_BUILD=", "DISPATCH_REPLICAS=0",
    "DISPATCH_COMMAND=\(if .database == "cloudsql" then "/bin/sh, -ec" else "/usr/local/bin/envoy-dispatch" end)",
    "DISPATCH_MIGRATE_STEP=\(if .migrate_step == true then "on" else "" end)",
    "DISPATCH_OUTBOX_LANE_WINDOW=\(.outbox_lane_window // "")",
    "ENVOY_SERVICE=\(if .session_list then "session-list" else "dispatch-listener" end)",
    "GRACE_SECONDS=\(.grace_seconds // $grace)", "PRESTOP_SECONDS=\(.prestop_seconds // $prestop)",
    "ENVOY_IMAGE=\(.images.dispatch)", "LOADGEN_IMAGE=\(.images.loadgen)", "LOG_RUN=\(.log_run)", "LISTENER_IMAGE=\(.images.listener)", "NATS_IMAGE=\(.images.nats)", "DISPATCH_LISTENER_REPLICAS=0",
    "PG_IMAGE=\(.images.postgres)", "PG_EXTENSIONS_IMAGE=\(.images.postgres_extensions // $pg_extensions)",
    "SOCAT_IMAGE=\(.images.socat)", "RUNNER_IMAGE=\(.images.runner)",
    ($listener_sizes + . | "LISTENER_CPU=\(.listener_cpu)", "LISTENER_MEMORY=\(.listener_memory)", "LISTENER_COMPUTE_CLASS=\(.listener_compute_class // "")",
      "DISPATCH_LISTENER_CPU=\(.dispatch_listener_cpu)", "DISPATCH_LISTENER_MEMORY=\(.dispatch_listener_memory)"),
    "PG_TIER=\(.postgres.tier)", "PG_CPU=\(.postgres.cpu)", "PG_MEMORY=\(.postgres.memory)",
    "PG_VOLUME=\(.postgres.volume)", "PG_LOG_VOLUME=\(.postgres.log_volume // $pg_log_volume)", "PG_DATA_SNAPSHOT=\(.from_snapshot // "")", "PG_COMPUTE_CLASS=\(.postgres.compute_class // "")",
    "RUNNER_CPU=\(.runner.cpu // $runner_cpu)", "RUNNER_MEMORY=\(.runner.memory // $runner_memory)", "RUNNER_COMPUTE_CLASS=\(.runner.compute_class // "")",
    "NATS_CLAIM=\(.hub_claim_gi // $hub_claim_default)Gi", "RUNNER_DEADLINE=\(.runner_deadline_seconds // $runner_deadline)",
    "PG_MAX_CONNECTIONS=\(.postgres.settings.max_connections)",
    "PG_SHARED_BUFFERS=\(.postgres.settings.shared_buffers)",
    "PG_EFFECTIVE_CACHE_SIZE=\(.postgres.settings.effective_cache_size)",
    "PG_WORK_MEM=\(.postgres.settings.work_mem)",
    "PG_MAINTENANCE_WORK_MEM=\(.postgres.settings.maintenance_work_mem)",
    (.postgres.settings | if .max_locks_per_transaction == null then empty else
       "PG_MAX_LOCKS_PER_TRANSACTION=\(.max_locks_per_transaction)", "PG_MAX_WORKER_PROCESSES=\(.max_worker_processes)",
       "PG_MAX_PARALLEL_WORKERS=\(.max_parallel_workers)", "PG_MAX_PARALLEL_WORKERS_PER_GATHER=\(.max_parallel_workers_per_gather)",
       "PG_MAX_PARALLEL_MAINTENANCE_WORKERS=\(.max_parallel_maintenance_workers)", "PG_WAL_COMPRESSION=\(.wal_compression)",
       "PG_MEMTABLE_PAGES_THRESHOLD=\(."pg_textsearch.memtable_pages_threshold")" end),
    "ACCOUNT_JWT=\(.secrets.account_token)",
    "OIDC_KEY_ID=\(.oidc_key.kid)", "OIDC_KEY_X=\(.oidc_key.x)", "OIDC_KEY_Y=\(.oidc_key.y)",
    "BILLING_LABEL_KEY=\($billing_key)", "OMP_SESSION=\(.session // "")",
    "PG_PASSWORD=\(.secrets.pg_password)", "DISPATCH_TOKEN=\(.secrets.dispatch_token)",
    "LISTENER_TOKEN=\(.secrets.listener_token)", "SIGNING_KEY=\(.secrets.signing_key)", "PUSH_VAPID_KEY=\(.secrets.push_vapid_key)",
    "ENVOY_SERVICE=\(if .session_list then "session-list" else "dispatch-listener" end)",
    "DSN_DBNAME=dispatch", "DATABASE_URL_KEY=DATABASE_URL",
    (if .database == "cloudsql" then
       "DSN_HOST=\(.cloudsql.host)", "DSN_PORT=\(.cloudsql.port)", "DSN_LOGIN_SECRET=\(.cloudsql.login_secret)",
       "DSN_SSLMODE=require", "DSN_INSTANCE=\(.cloudsql.instance)"
     else
       "DSN_HOST=\($p)postgres.\(.namespace).svc", "DSN_PORT=5432", "DSN_LOGIN_SECRET=\($p)postgres-credentials",
       "DSN_SSLMODE=disable", "DSN_INSTANCE=\($p)postgres"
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
    (if .stub_embed != null then "STUB_EMBED_KEY=\(.secrets.stub_embed_key)" else empty end),
    (if .stub_embed_ip != null then "STUB_EMBED_HOST=\(.stub_embed_host)", "STUB_EMBED_ALIAS=\(.stub_embed_host | sub(":[0-9]+$"; ""))",
       "STUB_EMBED_DEPLOYMENT=\(.stub_embed_deployment)", "STUB_EMBED_IP=\(.stub_embed_ip)" else empty end)' \
    --arg billing_key "$billing_key" --arg pg_extensions "$PG_EXTENSIONS_IMAGE" --arg pg_log_volume "$PG_LOG_VOLUME_DEFAULT" --argjson listener_sizes "$LISTENER_SIZES_DEFAULT" --arg grace "$GRACE_SECONDS_DEFAULT" --arg prestop "$PRESTOP_SECONDS_DEFAULT" --arg stub_port "$STUB_MERGE_WINDOW_PORT" \
    --arg mw_sample "$STUB_MERGE_WINDOW_SAMPLE_PATH" --arg legion_port "$STUB_LEGION_PORT" --arg hub_claim_default "$HUB_CLAIM_DEFAULT_GI" --arg p "$P" \
    --arg runner_deadline "$RUNNER_DEADLINE_SECONDS" --arg runner_cpu "$RUNNER_CPU_DEFAULT" --arg runner_memory "$RUNNER_MEMORY_DEFAULT"
}

# The values that put the Auth Proxy beside the replay's servers or beside the driver ($1), none on a run
# that connects directly. The servers' login goes to it; the driver's own stays the direct one, which all
# that is no load of the replay takes.
sql_proxy_values() {
  # shellcheck disable=SC2016 # $side is jq's variable
  jq -r --arg side "$1" '.sql_proxy // empty | "SQL_PROXY_IMAGE=\(.image)", "SQL_PROXY_SERVICE_ACCOUNT=\(.service_account)",
    "SQL_PROXY_ADMIN_ADDRESS=\(.admin_address)", "SQL_PROXY_CONNECTION=\(.connection_name)",
    "SQL_PROXY_CPU=\(.[$side].cpu)", "SQL_PROXY_MEMORY=\(.[$side].memory)"' "$STATE" || return 1
  [ "$1" != servers ] || ! state_is '.sql_proxy != null' || printf '%s\n' "${SQL_PROXY_DSN[@]}"
}

require_own_issuer() {
  [ -n "$(state '.oidc_key.kid // empty')" ] ||
    die "$CMD: run $RUN's state.json holds no oidc_key: a cluster.sh from before the copy served its own token issuer made it, so its manifests no longer render. Nothing was changed. Take it down and start a new run: cluster.sh down --namespace $NS, then cluster.sh up"
}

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

pg_tier() {
  local cpu=$1 gi=$2 mb=$(($2 * 1024))
  ((gi >= 4)) || die "db-size: Cloud SQL's custom tiers start at 3.75 GB; give at least 4Gi"
  jq -n --argjson cpu "$cpu" --argjson mb "$mb" --argjson gi "$gi" --argjson conns "$PRODUCTION_MAX_CONNECTIONS" --argjson large "$PG_LARGE_CPUS" '{
    tier: "db-custom-\($cpu)-\($mb)", cpu: "\($cpu)", memory: "\($gi)Gi",
    settings: ({max_connections: "\($conns)", shared_buffers: "\($mb / 3 | floor)MB",
      effective_cache_size: "\($mb * 4 / 10 | floor)MB", work_mem: "4MB",
      maintenance_work_mem: "64MB", max_wal_size: "8192MB"}
      + if $cpu < $large then {} else {max_connections: "2600", shared_buffers: "\($mb * 328 / 1000 | floor)MB",
        effective_cache_size: "\($mb * 394 / 1000 | floor)MB", max_locks_per_transaction: "1024",
        max_worker_processes: "24", max_parallel_workers: "16", max_parallel_workers_per_gather: "2",
        max_parallel_maintenance_workers: "0", wal_compression: "lz4", "pg_textsearch.memtable_pages_threshold": "192"} end)}'
}

PG_LOAD_WAL_GB=32

pg_in_cluster() { [ "$(state '.database // "incluster"')" = incluster ]; }

pg_wal_size() {
  local want=$1 tries
  { psql_write postgres "alter system set max_wal_size = '$want'" && psql_write postgres 'select pg_reload_conf()'; } >/dev/null ||
    die "$CMD: setting max_wal_size of the copy's Postgres to $want failed"
  for ((tries = 0; tries < 20; tries++)); do
    [ "$(psql_at postgres "select pg_size_bytes(current_setting('max_wal_size')) = pg_size_bytes('$want')")" != t ] || return 0
    sleep 0.5
  done
  die "$CMD: max_wal_size of the copy's Postgres is $(psql_at postgres 'show max_wal_size') after its reload, not $want"
}

pg_wal_for_load() {
  local volume gb
  pg_in_cluster || return 0
  volume=$(state .postgres.volume)
  gb=$((${volume%Gi} / 20))
  ((gb <= PG_LOAD_WAL_GB)) || gb=$PG_LOAD_WAL_GB
  ((gb >= 2)) || return 0
  pg_wal_size "${gb}GB"
  note "$CMD: max_wal_size of the copy's Postgres is ${gb}GB while its data is written, a twentieth of the claim and at most ${PG_LOAD_WAL_GB}GB; it is production's $(state .postgres.settings.max_wal_size) again before Dispatch starts"
}

pg_as_production() {
  pg_in_cluster || return 0
  pg_wal_size "$(state .postgres.settings.max_wal_size)"
  psql_maintenance postgres checkpoint >/dev/null || die "$CMD: the checkpoint of the copy's Postgres failed"
  pg_settings_check
}

pg_settings_check() {
  local wants differ
  pg_in_cluster || return 0
  wants=$(state '.postgres.settings | to_entries | map("(\u0027\(.key)\u0027, \u0027\(.value)\u0027)") | join(", ")') || die "$CMD: reading the tier's settings from state.json failed"
  differ=$(psql_at postgres "select coalesce(string_agg(format('%s is %s, not %s', name, current_setting(name), want), '; '), '')
    from (values $wants) as tier(name, want)
    where case when want ~ '^[0-9]+\$' then (select s.setting from pg_catalog.pg_settings s where s.name = tier.name) is distinct from want
      when want ~ '^[0-9]+(kB|MB|GB)\$' then pg_size_bytes(current_setting(name)) <> pg_size_bytes(want)
      else current_setting(name) <> want end") ||
    die "$CMD: reading the settings of the copy's Postgres failed"
  [ -z "$differ" ] || die "$CMD: the copy's Postgres does not have the settings of its tier, production's: $differ"
}

pg_parameters_unlogged() {
  local db=$1 values
  pg_in_cluster || return 0
  values=$(psql_at "$db" "select current_setting('log_parameter_max_length') || ' ' || current_setting('log_parameter_max_length_on_error')") ||
    die "$CMD: reading role dispatch's log settings on a new connection to database $db failed"
  [ "$values" = "0 0" ] ||
    die "$CMD: a new connection of role dispatch to database $db has log_parameter_max_length and log_parameter_max_length_on_error at '$values', not '0 0', so Postgres would log its statements' parameters"
}

pg_logs_privately() {
  [ "$(psql_at postgres "select current_setting('logging_collector') || ' ' || current_setting('log_directory') || '/' || current_setting('log_filename')")" = "on $PG_LOG_FILE" ]
}

pg_parameters_unlog() {
  pg_in_cluster || return 0
  pg_logs_privately ||
    die "$CMD: the copy's Postgres does not write its log to $PG_LOG_FILE on its pod's private volume, so its container's log could quote the source's data; nothing was changed"
  psql_write postgres 'alter role dispatch set log_parameter_max_length = 0; alter role dispatch set log_parameter_max_length_on_error = 0' >/dev/null ||
    die "$CMD: keeping statement parameters out of Postgres's log for role dispatch failed"
  pg_parameters_unlogged dispatch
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
    die "$CMD: run $run is not the run that is up in $NS: run $lock_run is, and the copy's fixed names (the pods ${P}runner and ${P}postgres-0, the deployments ${P}dispatch and ${P}listener) all reach its copy, so a command of run $run would drive run $lock_run's. cluster.sh status --namespace $NS reads run $lock_run; cluster.sh collect --namespace $NS --run $run packs run $run's results; cluster.sh down --namespace $NS --run $run removes what is left of run $run."
  fi
  valid run "$run" || die "run id '$run' is not one cluster.sh makes"
  set_run "$run"
  [ -f "$STATE" ] || die "no $STATE: run $run was not started from this pod (LOADTEST_CLUSTER_ROOT $CLUSTER_ROOT)"
  [ "$(jq -r .namespace "$STATE")" = "$NS" ] || die "run $run is in namespace $(jq -r .namespace "$STATE"), not $NS"
  pid_ns_check
  register_command
  unindexed_documents_keep
  [ -n "${OPT[migrate-deadline]:-}" ] || return 0
  # shellcheck disable=SC2016 # $s is jq's variable
  state_set '.migrate_deadline_seconds = ($s | tonumber)' --arg s "${OPT[migrate-deadline]}"
  note "migrate step: the migrate Job and the rank Job of run $RUN have activeDeadlineSeconds ${OPT[migrate-deadline]} from now on (--migrate-deadline), and this run waits for each $MIGRATE_WAIT_SLACK_SECONDS s more"
}

unindexed_documents_keep() {
  [ -n "${OPT[unindexed-documents]:-}" ] && [ -z "${LOADTEST_TENFOLD_STEP:-}" ] || return 0
  # shellcheck disable=SC2016 # $n is jq's variable
  state_set '.unindexed_documents = ($n | tonumber)' --arg n "${OPT[unindexed-documents]}"
  note "seed-finish: from now on the waits of run $RUN for the block index and the reference forms end at ${OPT[unindexed-documents]} documents (--unindexed-documents)"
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
TENFOLD_COPY_DONE=tenfold-copy-done.json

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
  RUNNER_POD="" SOURCE_DATA=""
  [ -f "$STATE" ] || return 0
  RUNNER_POD=$(jq -r '.runner_pod // ""' "$STATE")
  SOURCE_DATA=$(jq -r 'if .restore or .from_snapshot then "1" else "" end' "$STATE")
}

state() { jq -r "$1" "$STATE"; }

state_is() {
  local v
  v=$(state "$1") || die "reading $1 from state.json failed"
  [ "$v" = true ]
}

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

loadgen_local() { LOADTEST_ROOT=$RUN_DIR "$LOADGEN" "$@"; }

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

pg_url() { printf 'postgres://dispatch:%s@%spostgres.%s.svc:5432/dispatch?sslmode=disable\n' "$(state .secrets.pg_password)" "$P" "$NS"; }

credentials() {
  replay_api_tokens && pg_url
}

replay_api_tokens() {
  jq -r '.secrets.dispatch_token, .secrets.listener_token' "$STATE"
}

RUNNER_SECRETS=/work/secrets

# shellcheck disable=SC2016 # expanded by the runner's sh
RUNNER_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && for f in dispatch-token listener-token pg-url; do IFS= read -r v && printf "%s\n" "$v" >"$secrets/$f" || exit 1; done) || { rm -rf -- "$secrets"; exit 1; }'

# shellcheck disable=SC2016 # expanded by the runner's sh
REPLAY_RUN_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; enc() { printf %s "$1" | od -An -tx1 -v | tr -d '"'"' \n'"'"' | sed '"'"'s/../%&/g'"'"'; }; (umask 077 && for f in dispatch-token listener-token; do IFS= read -r v && printf "%s\n" "$v" >"$secrets/$f" || exit 1; done && printf "postgres://%s:%s@%s:%s/dispatch?sslmode=%s\n" "$(enc "$DSN_USER")" "$(enc "$DSN_PASSWORD")" "$DSN_HOST" "$DSN_PORT" "$DSN_SSLMODE" >"$secrets/pg-url") || { rm -rf -- "$secrets"; exit 1; }'

# shellcheck disable=SC2016 # expanded by the runner's sh
RUNNER_SECRETS_CLEANUP='trap "rm -rf -- \"\$secrets\"" EXIT; trap "exit 143" HUP INT TERM; '

# shellcheck disable=SC2016 # expanded by the runner's sh
STUB_EMBED_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && IFS= read -r v && printf "%s\n" "$v" >"$secrets/stub-embed-key") || { rm -rf -- "$secrets"; exit 1; }'

STUB_CHAT_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/stub-chat-token}
STUB_LEGION_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/stub-legion-tokens}

STUB_IDENTITY_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/sign-in-client-secret}
WEBHOOK_SECRET_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/github-webhook-secret}
STUB_BROKER_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/stub-broker-token}


kube_lock_get() {
  kube get configmap "$LOCK" --ignore-not-found -o json || die "kubectl could not read ConfigMap $LOCK in $NS"
}

copy_is_ours() {
  local lock try rc err ans=2 errs=/dev/null
  for ((try = 1; try <= LOCK_READ_TRIES; try++)); do
    rc=0
    ((try < LOCK_READ_TRIES)) || errs=$(mktemp "${TMPDIR:-/tmp}/lock-read.XXXXXX" 2>/dev/null) || errs=/dev/null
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
    if [ "$name" = sampler ]; then
      kill -TERM "$pid" 2>/dev/null || true
    else
      kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
    fi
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
SAMPLE_SCRIPT='u=; [ ! -r /proc/uptime ] || read -r u _ </proc/uptime; echo "uptime $u"
m=; [ ! -r /proc/cpuinfo ] || m=$(grep -m 1 "^model name" /proc/cpuinfo); echo "cpu_model ${m#*: }"
while :; do
  for f in cpu.stat cpu.max memory.current memory.stat memory.max; do [ -r "/sys/fs/cgroup/$f" ] || echo "error /sys/fs/cgroup/$f is not readable"; done
  grep -E "^(usage_usec|throttled_usec|nr_periods|nr_throttled) " /sys/fs/cgroup/cpu.stat
  echo "cpu_max $(cat /sys/fs/cgroup/cpu.max)"
  echo "memory_current $(cat /sys/fs/cgroup/memory.current)"
  grep "^inactive_file " /sys/fs/cgroup/memory.stat
  m=; read -r m </sys/fs/cgroup/memory.max; echo "memory_max $m"
  [ ! -r /proc/diskstats ] || { last=/; while read -r _ _ dev _ _ _ _ writes _ sectors _; do case $last in *[0-9]) part=${last}p ;; *) part=$last ;; esac; case $dev in loop* | ram* | zram* | "$part"[0-9]*) ;; *) last=$dev; echo "diskstat $dev $writes $sectors" ;; esac; done </proc/diskstats; }
  echo end
  sleep "$1"
done'

role_target() {
  T_POD=""
  case $1 in
    dispatch) T_ROLE=dispatch T_CONTAINER=envoy-dispatch ;;
    pprof) T_ROLE=dispatch T_CONTAINER=pprof ;;
    dispatch-sql-proxy) T_ROLE=dispatch T_CONTAINER=cloud-sql-proxy ;;
    runner-sql-proxy) T_ROLE=runner T_CONTAINER=cloud-sql-proxy ;;
    postgres) T_ROLE=postgres T_CONTAINER=postgres ;;
    nats-[0-2]) T_ROLE=nats T_CONTAINER=nats T_POD=$P$1 ;;
    listener | dispatch-listener) T_ROLE=$1 T_CONTAINER=envoy-listener ;;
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
  printf '{"at":"%s","role":"%s","deployment":"%s","pod":"%s","container":"%s","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"memory_max":"","error":"%s"}\n' \
    "$AT" "$1" "${6:-}" "$2" "$3" "$msg" >>"$5"
}

parse_samples() {
  local role=$1 pod=$2 ctr=$3 out=$4 dep=${5:-} line usage="" thr="" cmax="" cur="" inact="" mmax="" disks="" err="" uptime=null model="" periods=null throttled=null
  local disk_re='^diskstat ([^"\[:space:][:cntrl:]]+) (0|[1-9][0-9]*) (0|[1-9][0-9]*)$'
  while IFS= read -r -t 30 line; do
    case $line in
      "uptime "*) [[ ! ${line#* } =~ ^[0-9]+(\.[0-9]+)?$ ]] || uptime=${line#* } ;;
      "cpu_model "*)
        model=${line#* }
        model=${model//\\/\\\\}
        model=${model//\"/\\\"}
        model=${model//[$'\001'-$'\037']/ }
        ;;
      "usage_usec "*) usage=${line#* } ;;
      "throttled_usec "*) thr=${line#* } ;;
      "nr_periods "*) [[ ! ${line#* } =~ ^[0-9]+$ ]] || periods=${line#* } ;;
      "nr_throttled "*) [[ ! ${line#* } =~ ^[0-9]+$ ]] || throttled=${line#* } ;;
      "cpu_max "*) cmax=${line#* } ;;
      "memory_current "*) cur=${line#* } ;;
      "inactive_file "*) inact=${line#* } ;;
      "memory_max "*) mmax=${line#* } ;;
      "diskstat "*)
        [[ ! $line =~ $disk_re ]] ||
          disks+="${disks:+,}{\"device\":\"${BASH_REMATCH[1]}\",\"writes\":${BASH_REMATCH[2]},\"sectors_written\":${BASH_REMATCH[3]}}"
        ;;
      "error "*) err+="${err:+; }${line#* }" ;;
      end)
        if [ -z "$err" ] && [[ $usage =~ ^[0-9]+$ && $thr =~ ^[0-9]+$ && $cur =~ ^[0-9]+$ && $inact =~ ^[0-9]+$ ]] &&
          [[ $cmax =~ ^(max|[0-9]+)\ [0-9]+$ && $mmax =~ ^(max|[0-9]+)$ ]]; then
          sample_at
          printf '{"at":"%s","role":"%s","deployment":"%s","pod":"%s","container":"%s","usage_usec":%s,"throttled_usec":%s,"nr_periods":%s,"nr_throttled":%s,"cpu_max":"%s","memory_current":%s,"inactive_file":%s,"memory_max":"%s","uptime_s":%s,"cpu_model":"%s","diskstats":[%s],"error":""}\n' \
            "$AT" "$role" "$dep" "$pod" "$ctr" "$usage" "$thr" "$periods" "$throttled" "$cmax" "$cur" "$inact" "$mmax" "$uptime" "$model" "$disks" >>"$out"
        else
          emit_error "$role" "$pod" "$ctr" "incomplete read: ${err:-usage_usec=$usage throttled_usec=$thr cpu.max=$cmax memory.current=$cur inactive_file=$inact memory.max=$mmax}" "$out" "$dep"
        fi
        usage="" thr="" cmax="" cur="" inact="" mmax="" disks="" err="" periods=null throttled=null
        ;;
    esac
  done
}

sample_role_once() {
  local role=$1 out=$2 pods pod dep="" every=5 errf kpid
  role_target "$role"
  [ -z "${3:-}" ] || T_POD=$3
  errf=$(mktemp "$RUN_DIR/tmp/sampler.XXXXXX")
  if ! pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$T_ROLE" -o json 2>"$errf"); then
    emit_error "$role" "" "$T_CONTAINER" "pod lookup failed: $(tr '\n' ' ' <"$errf")" "$out"
  elif pod=$(running_pod "$pods" "$T_ROLE" "$T_POD") && [ -z "$pod" ]; then
    emit_error "$role" "" "$T_CONTAINER" "no running pod with labels $RUN_LABEL=$RUN,$ROLE_LABEL=$T_ROLE${T_POD:+ named $T_POD}" "$out"
  else
    if [ "$T_ROLE" = dispatch ]; then
      dep=$(jq -r --arg p "$pod" --arg l "$DEPLOYMENT_LABEL" '[.items[] | select(.metadata.name == $p) | .metadata.labels[$l] // ""][0] // ""' <<<"$pods")
      [ "$T_CONTAINER" != envoy-dispatch ] ||
        [ "$(jq -r --arg p "$pod" --arg l "$API_LABEL" '[.items[] | select(.metadata.name == $p) | .metadata.labels[$l] // ""][0] // ""' <<<"$pods")" != true ] ||
        every=1
    fi
    parse_samples "$role" "$pod" "$T_CONTAINER" "$out" "$dep" < <(exec kubectl -n "$NS" exec "$pod" -c "$T_CONTAINER" -- sh -c "$SAMPLE_SCRIPT" sh "$every" 2>"$errf")
    kpid=$!
    kill "$kpid" 2>/dev/null || true
    wait "$kpid" 2>/dev/null || true
    emit_error "$role" "$pod" "$T_CONTAINER" "the kubectl exec stream ended or went silent for 30 s: $(tr '\n' ' ' <"$errf" | tail -c 400)" "$out" "$dep"
  fi
  rm -f -- "$errf"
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

sample_pod_loop() {
  local role=$1 out=$2 pod=$3 errf=""
  trap '[ -z "${errf:-}" ] || rm -f -- "$errf"; exit 143' TERM
  while [ -n "$(find_pod dispatch "$pod" 2>/dev/null || echo unread)" ]; do
    sample_role_once "$role" "$out" "$pod" || true
    sleep 5
  done
}

stop_sampler_tree() {
  local pid=$1 parent=$2 stat start child
  local -a fields kids=()
  { read -r stat <"/proc/$pid/stat"; } 2>/dev/null || return 0
  read -ra fields <<<"${stat##*) }"
  [ "${fields[1]}" = "$parent" ] || return 0
  start=${fields[19]}
  kill -STOP -- "$pid" 2>/dev/null || return 0
  while :; do
    { read -r stat <"/proc/$pid/stat"; } 2>/dev/null || return 0
    read -ra fields <<<"${stat##*) }"
    if [ "${fields[1]}" != "$parent" ] || [ "${fields[19]}" != "$start" ]; then
      kill -CONT -- "$pid" 2>/dev/null || true
      return 0
    fi
    case ${fields[0]} in
      T | t) break ;;
      Z | X) return 0 ;;
    esac
  done
  for stat in /proc/"$pid"/task/*/children; do
    kids=()
    { read -ra kids <"$stat"; } 2>/dev/null || true
    for child in "${kids[@]}"; do stop_sampler_tree "$child" "$pid"; done
  done
  kill -KILL -- "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

sampler_exit() {
  local rc=$? child kids=()
  trap - EXIT
  trap '' TERM
  { read -ra kids <"/proc/$BASHPID/task/$BASHPID/children"; } 2>/dev/null || true
  for child in "${kids[@]}"; do stop_sampler_tree "$child" "$BASHPID"; done
  rm -f -- "$RUN_DIR/sampler.pid"
  exit "$rc"
}

cmd__sampler() {
  parse "namespace run" "" "$@"
  use_run any-run
  local -
  set -m
  trap sampler_exit EXIT
  trap 'exit 143' TERM
  printf '%s\n' "$$" >"$RUN_DIR/sampler.pid"
  local role roles=("${SAMPLE_ROLES[@]}")
  [ "$(state '.database // "incluster"')" != cloudsql ] || roles=("${roles[@]/postgres/}")
  ! state_is '.sql_proxy != null' || roles+=(dispatch-sql-proxy runner-sql-proxy)
  for role in "${roles[@]}"; do
    case $role in
      "") ;;
      dispatch | pprof | dispatch-sql-proxy) (set +m; sample_dispatch_loop "$role" "$RUN_DIR/cgroup.jsonl") & ;;
      *) (set +m; sample_role_loop "$role" "$RUN_DIR/cgroup.jsonl") & ;;
    esac
  done
  (set +m; hub_store_watch "$RUN_DIR/$HUB_STORE_READINGS" "$RUN_DIR/$HUB_STREAM_READINGS") &
  sampler_wait
}

sampler_wait() {
  local misses=0 why=""
  while [ -z "$why" ]; do
    sleep 60 &
    wait "$!"
    if [ ! -d "$RUN_DIR" ]; then
      why="the run directory $RUN_DIR is gone"
    elif daemon_alive heartbeat; then
      misses=0
    elif ((++misses >= SAMPLER_GRACE_CHECKS)); then
      why="no heartbeat of run $RUN has been alive for $((SAMPLER_GRACE_CHECKS * 60)) s"
    fi
  done
  note "sampler: $why; stopping every role loop with its kubectl exec, and exiting"
  exit 0
}


# source_private WHAT COMMAND...: runs COMMAND. SOURCE_DATA is set on a database that came from a dump,
# from the restore's start and in each later command of that run (set_run): the scrub leaves the text of
# every project that is not private, and an error can quote it. So COMMAND's output reaches the caller
# only where it ends with 0, and what else it says goes to the run's private log.
source_private() {
  local what=$1 log said_in rc=0
  shift
  if [ -z "$SOURCE_DATA" ]; then
    "$@"
    return
  fi
  log=$RUN_DIR/logs/private.log
  said_in=$(mktemp -d "${TMPDIR:-/tmp}/cluster-private.XXXXXX") || return 1
  "$@" >"$said_in/out" 2>"$said_in/err" || rc=$?
  if ((rc == 0)); then
    cat -- "$said_in/out"
    : >"$said_in/out"
  fi
  if ((rc != 0)) || [ -s "$said_in/err" ]; then
    (umask 077 && {
      printf '%s %s: exit %s\n' "$(utc_now)" "$what" "$rc"
      cat -- "$said_in/err" "$said_in/out"
    } >>"$log") || note "what $what said could not be written to $log"
  fi
  ((rc == 0)) ||
    note "$what failed, and what it said is private: class $(failure_class <"$said_in/err"), exit $rc, stage ${LOADTEST_TENFOLD_STEP:-${CMD:-none}}, at $(utc_now); its private log is $log"
  rm -rf -- "$said_in"
  return "$rc"
}

message_place() {
  if [ -n "$SOURCE_DATA" ]; then echo "in the private log named above"; else echo above; fi
}

psql_at() {
  source_private "psql in the Postgres pod ${P}postgres-0" \
    kube_read exec "${P}postgres-0" -c postgres -- "${PG_POD_PSQL[@]}" -d "$1" -v ON_ERROR_STOP=1 ${SOURCE_DATA:+-v VERBOSITY=verbose} -At -c "$2"
}
psql_write() {
  postgres_exec "${PG_POD_PSQL[@]}" -d "$1" -v ON_ERROR_STOP=1 ${SOURCE_DATA:+-v VERBOSITY=verbose} -At -c "$2"
}
psql_maintenance() {
  postgres_exec -t "$((PG_MAINTENANCE_SECONDS + 60))" psql -X -U dispatch -d "$1" -v ON_ERROR_STOP=1 ${SOURCE_DATA:+-v VERBOSITY=verbose} -At \
    -c "set statement_timeout = '${PG_MAINTENANCE_SECONDS}s'" -c "$2"
}

copy_exec() {
  local pod=$1 container=$2 what=$3 seconds=$COPY_EXEC_SECONDS stdin=()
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
  if [ -z "$seconds" ]; then
    source_private "a command in $what" kube_for "$COPY_EXEC_SECONDS" exec "${stdin[@]}" "$pod" -c "$container" -- "$@"
  elif ((${#stdin[@]} > 0)); then
    source_private "a command in $what" copy_exec_apart "$pod" "$container" "$what" "$seconds" "$@"
  else
    source_private "a command in $what" copy_exec_apart "$pod" "$container" "$what" "$seconds" "$@" </dev/null
  fi
}

copy_exec_apart() {
  local pod=$1 container=$2 what=$3 seconds=$4 said rc=0
  shift 4
  said=$(mktemp -d "${TMPDIR:-/tmp}/cluster-exec.XXXXXX") || return 1
  if cat >"$said/in"; then exec_apart "$@" || rc=$?; else rc=1; fi
  rm -rf -- "$said"
  return "$rc"
}

exec_look() { kube exec "$pod" -c "$container" -- sh -c "$EXEC_LOOK_SCRIPT" loadtest-exec-look "$@"; }

exec_apart() {
  local id=$BASHPID-${EPOCHREALTIME/[.,]/} at="" look ended deadline pause=1 refused=0 file size sizes NOW
  timer_now "exec start"
  deadline=$((NOW + seconds))
  while :; do
    look=""
    if [ -z "$at" ]; then
      if at=$(kube_for "$seconds" exec -i "$pod" -c "$container" -- sh -c "$EXEC_START_SCRIPT" loadtest-exec-start "$id" "$(($(wc -c <"$said/in")))" "$@" <"$said/in" 2>"$said/start"); then
        [[ $at == */loadtest-exec-"$id" ]] || at=""
      else
        at=""
        ((++refused < EXEC_REFUSALS)) || {
          cat -- "$said/start" >&2
          return 1
        }
      fi
    fi
    [ -z "$at" ] || look=$(exec_look look "$at" 2>/dev/null) || look=""
    [[ ! $look =~ ^ended\ [0-9]+\ [0-9]+\ [0-9]+$ ]] || break
    if [ "$look" = gone ]; then
      note "the step in $what ended without an exit status (its container restarted, it was killed, or its disk is full)"
      cat -- "$said/start" >&2
      exec_look left "$at" >&2 2>/dev/null || true
      exec_said
      return 1
    fi
    if [ "$look" != runs ] && ended=$(pod_ended "$pod"); then
      note "the step in $what has no exit status: the pod $pod has ended ($ended)"
      return 1
    fi
    timer_now "exec look"
    if ((NOW >= deadline)); then
      [ -z "$at" ] || exec_look stop "$at" >/dev/null 2>&1 || true
      exec_said
      return 124
    fi
    sleep "$pause"
    ((pause >= EXEC_LOOK_SECONDS)) || pause=$((pause + 1))
  done
  read -r _ rc sizes <<<"$look"
  timer_now "exec read"
  deadline=$((NOW + EXEC_READ_SECONDS))
  for file in out err; do
    size=${sizes%% *} sizes=${sizes#* }
    while :; do
      exec_look read "$at" "$file" >"$said/$file" 2>/dev/null || true
      [ "$(($(wc -c <"$said/$file")))" != "$size" ] || break
      timer_now "exec read again"
      if ((NOW >= deadline)) || ended=$(pod_ended "$pod"); then
        note "the step in $what ended with $rc, and its $size bytes of $file could not be read (the pod $pod: ${ended:-no answer in $EXEC_READ_SECONDS s})"
        return 1
      fi
      sleep "$EXEC_LOOK_SECONDS"
    done
  done
  exec_look remove "$at" >/dev/null 2>&1 || true
  cat -- "$said/out"
  cat -- "$said/err" >&2
  return "$rc"
}

# What a step with no exit status had said, as far as one read gives it.
exec_said() {
  [ -n "$at" ] || return 0
  exec_look read "$at" out 2>/dev/null || true
  exec_look read "$at" err >&2 2>/dev/null || true
}

postgres_exec() { copy_exec "${P}postgres-0" postgres "the Postgres pod ${P}postgres-0" "$@"; }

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
  out=$(kube_read exec "${P}postgres-0" -c postgres -- df -B1 --output=size,used,avail "$PG_DATA_MOUNT" 2>&1) || rc=$?
  if ((rc != 0)); then
    printf 'df of %s in %s failed (exit %s): %s\n' "$PG_DATA_MOUNT" "${P}postgres-0" "$rc" "$(tr '\n' ' ' <<<"$out")"
    return 1
  fi
  if awk '$1 ~ /^[0-9]+$/ && $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ { print $1, $2, $3; found = 1; exit }
    END { exit !found }' <<<"$out"; then
    return 0
  fi
  printf 'df of %s in %s gave no size, used and free bytes: %s\n' "$PG_DATA_MOUNT" "${P}postgres-0" "$(tr '\n' ' ' <<<"$out")"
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
  jq -nc --arg at "$(utc_now)" --rawfile why <(printf '%s' "$out") '{at: $at, error: $why}' >>"$file"
  note "reading the Postgres data volume failed: $out"
  return 1
}

pg_disk_low() {
  [ -n "$PG_DISK_SIZE" ] && ((PG_DISK_SIZE > 0)) || return 1
  ((PG_DISK_FREE * 100 < PG_DISK_SIZE * PG_DISK_MIN_FREE_PCT))
}

pg_disk_gib() { awk -v b="$1" 'BEGIN { printf "%.1f GiB", b / 1073741824 }'; }

pg_disk_detail() {
  printf '%s is %s, %s used, %s free (%s%% of it), under the %s%% (%s) a step needs; up --pg-volume SIZE gives a bigger volume (default %s), within the storage quota of the namespace' \
    "$PG_DATA_MOUNT" "$(pg_disk_gib "$PG_DISK_SIZE")" "$(pg_disk_gib "$PG_DISK_USED")" "$(pg_disk_gib "$PG_DISK_FREE")" \
    "$((PG_DISK_FREE * 100 / PG_DISK_SIZE))" "$PG_DISK_MIN_FREE_PCT" "$(pg_disk_gib $((PG_DISK_SIZE * PG_DISK_MIN_FREE_PCT / 100)))" \
    "$PG_VOLUME_DEFAULT"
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

hub_store_poll() {
  local file=$1 pod out size used reserve
  reserve=$(cat -- "$RUN_DIR/$HUB_STORE_RESERVE" 2>/dev/null) && [[ $reserve =~ ^[0-9]+$ ]] || reserve=0
  for pod in "${HUB_PODS[@]}"; do
    if ! out=$(hub_store_read "$pod"); then
      jq -nc --arg at "$(utc_now)" --arg pod "$pod" --rawfile why <(printf '%s' "$out") '{at: $at, pod: $pod, error: $why}' >>"$file"
      continue
    fi
    read -r size used <<<"$out"
    jq -nc --arg at "$(utc_now)" --arg pod "$pod" --argjson size "$size" --argjson used "$used" \
      '{at: $at, pod: $pod, size_bytes: $size, used_bytes: $used}' >>"$file"
    ((size == 0 || (used + reserve) * 100 <= size * HUB_STORE_STOP_PCT)) || hub_store_stop "$pod" "$size" "$used"
  done
}

hub_store_watch() {
  local polls=0
  while :; do
    hub_store_poll "$1" || true
    [ -z "${2:-}" ] || ((polls % HUB_STREAM_EVERY_POLLS)) || hub_stream_poll "$2" || true
    polls=$((polls + 1))
    sleep "$HUB_STORE_POLL_SECONDS"
  done
}

hub_stream_poll() {
  local pod out at
  pod=$(find_pod nats-box) && [ -n "$pod" ] || return 1
  at=$(utc_now)
  # shellcheck disable=SC2016
  out=$(kube_read exec "$pod" -c nats-box -- sh -c 'for s in $(nats --server "$1" stream ls --names); do nats --server "$1" stream info "$s" --json; done' \
    sh "nats://${P}nats.$NS.svc:4222") || return 1
  # shellcheck disable=SC2016
  jq -c --arg at "$at" '{at: $at, stream: .config.name, replicas: .config.num_replicas, bytes: .state.bytes, max_bytes: .config.max_bytes,
    discard: .config.discard}' <<<"$out" >>"$1"
}

hub_max_file_store() {
  kube_read exec "$P${HUB_PODS[0]}" -c nats -- wget -qO- "http://127.0.0.1:$HUB_MONITOR_PORT/varz" 2>/dev/null |
    jq -e '.jetstream.config.max_storage | numbers' 2>/dev/null || echo null
}

hub_store_stop() {
  local pod=$1 size=$2 used=$3 why f pid jobs job guard held
  [ ! -e "$RUN_DIR/$HUB_STORE_STOP" ] && [ ! -e "$RUN_DIR/$HUB_STORE_CUT" ] && [ -z "$HUB_STORE_STOPPED" ] || return 0
  held="$pod's claim holds $(pg_disk_gib "$used") of its $(pg_disk_gib "$size") ($(awk -v u="$used" -v s="$size" 'BEGIN { printf "%.1f", u * 100 / s }')%), past the $HUB_STORE_STOP_PCT% stop line"
  [ ! -s "$RUN_DIR/$HUB_STORE_RESERVE" ] || held+=" less the $(<"$RUN_DIR/$HUB_STORE_RESERVE") bytes the index swap keeps"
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

hub_store_stop_say() {
  [ -n "${RUN_DIR:-}" ] && [ -f "$RUN_DIR/$HUB_STORE_STOP" ] || return 0
  note "${CMD:-cluster.sh}: $(<"$RUN_DIR/$HUB_STORE_STOP")"
}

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
    --argjson sizing "{\"write_bytes_per_second\": $HUB_WRITE_BYTES_PER_SECOND, \"rate_multiple\": $HUB_R, ${OPT[share]:+\"share\": $HUB_S, }\"background_multiple\": $HUB_M,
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

hub_claim_inputs() {
  HUB_R=${OPT[rate-multiple]:-1} HUB_S=${OPT[share]:-1} HUB_M=${OPT[background-multiple]:-0} HUB_T=0 HUB_W=0 HUB_WU=$(replay_warmup_seconds)
  [ -z "${OPT[background-multiple]:-}" ] || HUB_T=$(duration_seconds "${OPT[phase-duration]}")
  [ -z "${OPT[duration]:-}" ] || HUB_W=$(duration_seconds "${OPT[duration]}")
  [ -z "${OPT[hold-before-window]:-}" ] || HUB_W=$((2 * HUB_W))
}

hub_claim_size() {
  local rate_words="--rate-multiple $HUB_R" rate_term=$HUB_R
  [ -z "${OPT[share]:-}" ] || rate_words+=" and --share $HUB_S" rate_term+=" × $HUB_S"
  read -r HUB_NEED_BYTES HUB_NEED_GI < <(awk -v b="$HUB_WRITE_BYTES_PER_SECOND" -v r="$HUB_R" -v s="$HUB_S" -v m="$HUB_M" -v t="$HUB_T" -v w="$HUB_W" \
    -v warm="$HUB_WU" -v pct="$HUB_STORE_STOP_PCT" -v floor="$HUB_CLAIM_FLOOR_GI" \
    'BEGIN { n = b * (r * s * (warm + w) + m * t); g = n * 100 / pct / 1073741824; c = int(g); if (c < g) c++; if (c < floor) c = floor; printf "%.0f %d\n", n, c }')
  HUB_NEED_WORDS="its window of $HUB_WU + $HUB_W s at $rate_words and its pre-window phase of $HUB_T s at --background-multiple $HUB_M write $HUB_WRITE_BYTES_PER_SECOND B/s × ($rate_term × ($HUB_WU + $HUB_W) + $HUB_M × $HUB_T) = $HUB_NEED_BYTES B ($(pg_disk_gib "$HUB_NEED_BYTES")) into each hub pod, which under the store watch's $HUB_STORE_STOP_PCT% stop line need a claim of ${HUB_NEED_GI}Gi"
}

hub_claim_given() {
  local cmd=$1 need=$2 why=$3 volume=${OPT[nats-volume]:-}
  [ -n "$volume" ] || return 0
  valid volume "$volume" || die "$cmd: --nats-volume '$volume' is not a whole number of Gi (for example ${HUB_CLAIM_DEFAULT_GI}Gi)"
  ((${volume%Gi} >= need)) || die "$cmd: --nats-volume $volume is below ${need}Gi: $why"
  HUB_CLAIM_GI=${volume%Gi}
}

nats_image_check() {
  [ -z "${OPT[nats-image]:-}" ] || valid image "${OPT[nats-image]}" ||
    die "$1: --nats-image '${OPT[nats-image]}' is not registry/repository@sha256:<digest>"
}

listener_sizes() {
  local cmd=$1 flag key value sizes=$LISTENER_SIZES_DEFAULT
  for flag in "${LISTENER_SIZE_FLAGS[@]}"; do
    value=${OPT[$flag]:-} key=${flag//-/_}
    [ -n "$value" ] || continue
    if [[ $flag == *-compute-class ]]; then
      valid label_value "$value" ||
        die "$cmd: --$flag '$value' is not a ComputeClass name, or none (default none): the class of the machine that ${flag%-compute-class} runs on, with no other pod of the namespace"
      [ "$value" != none ] || continue
    elif [[ $flag == *-cpu ]]; then
      valid dispatch_cpu "$value" ||
        die "$cmd: --$flag '$value' is not whole cores from 1 to 99 or millicores (for example 4 or 500m; default $(jq -r ".$key" <<<"$LISTENER_SIZES_DEFAULT"), production's): the CPU request and limit of ${flag%-cpu}"
    else
      valid dispatch_memory "$value" ||
        die "$cmd: --$flag '$value' is not a whole number of Gi from 1 to 96 (for example 4Gi; default $(jq -r ".$key" <<<"$LISTENER_SIZES_DEFAULT"), production's): the memory request and limit of ${flag%-memory}"
    fi
    sizes=$(jq -c --arg k "$key" --arg v "$value" '.[$k] = $v' <<<"$sizes") || die "$cmd: could not record --$flag"
  done
  printf '%s\n' "$sizes"
}

listeners_apply() {
  apply_manifest listener.yaml
  apply_manifest dispatch-listener.yaml
}

bus_apply() {
  apply_manifest nats.yaml
  listeners_apply
}

bus_ready() {
  kube_for $((POD_WAIT_SECONDS + 960)) rollout status "statefulset/${P}nats" --timeout=$((POD_WAIT_SECONDS + 900))s >/dev/null || die "NATS was not ready within $(((POD_WAIT_SECONDS + 900) / 60)) min"
}

bus_remove() {
  local objects=("statefulset/${P}nats") pods=() pod listing deadline=$((EPOCHSECONDS + 900))
  for pod in "${HUB_PODS[@]}"; do objects+=("persistentvolumeclaim/${P}nats-js-$P$pod") pods+=("pod/$P$pod"); done
  copy_is_ours "the StatefulSet ${P}nats" ||
    die "refusing to remove the copy's NATS in $NS: the lock does not give this run that StatefulSet (above)"
  kube delete "${objects[@]}" --ignore-not-found --cascade=foreground --wait=false >/dev/null ||
    die "kubectl could not delete the copy's NATS and its claims"
  while :; do
    listing=$(kube get "${objects[@]}" "${pods[@]}" --ignore-not-found -o name) || listing="(kubectl get failed)"
    [ -n "$listing" ] || break
    ((EPOCHSECONDS < deadline)) || die "15 min after the delete of the copy's NATS, $NS still has: $(tr '\n' ' ' <<<"$listing")"
    sleep 5
  done
  : >"$RUN_DIR/$HUB_STORE_READINGS"
}

hub_claims_wait() {
  local pg_gi=$1 pg_log_gi=$2 cmd=${3:-up} deadline=$(($(now) + HUB_CLAIM_WAIT_SECONDS)) have pod missing
  while :; do
    have=$(kube_read get pvc -l "$RUN_LABEL=$RUN" -o name) || have=""
    missing=""
    for pod in "${HUB_PODS[@]}"; do
      grep -qxF "persistentvolumeclaim/${P}nats-js-$P$pod" <<<"$have" || missing+="${missing:+, }${P}nats-js-$P$pod"
    done
    [ -n "$missing" ] || return 0
    (($(now) < deadline)) || break
    sleep "$HUB_CLAIM_POLL_SECONDS"
  done
  local hub_gi=$((${#HUB_PODS[@]} * HUB_CLAIM_GI)) pg_words=""
  ((pg_gi == 0)) || pg_words="the Postgres claim of ${pg_gi}Gi, its log's of ${pg_log_gi}Gi and "
  die "$cmd: the hub's claims $missing (${HUB_CLAIM_GI}Gi each) did not exist within $HUB_CLAIM_WAIT_SECONDS s of its apply; the run's claims sum to $((pg_gi + pg_log_gi + hub_gi))Gi (${pg_words}the hub's ${#HUB_PODS[@]} × ${HUB_CLAIM_GI}Gi), and a namespace quota (requests.storage) that other claims have taken since $cmd read it is the likely cause${HUB_CLAIM_WHY}"
}

nats_box() {
  local pod=${NATS_BOX_POD:-}
  if [ -z "$pod" ]; then
    pod=$(find_pod nats-box) || die "kubectl could not list the nats-box pod"
    [ -n "$pod" ] || die "no running nats-box pod in $NS"
  fi
  case "${1:-} ${2:-}" in
    "stream info" | "stream ls" | "kv ls") kube_read exec "$pod" -c nats-box -- nats --server "nats://${P}nats.$NS.svc:4222" "$@" ;;
    *) kube exec "$pod" -c nats-box -- nats --server "nats://${P}nats.$NS.svc:4222" "$@" ;;
  esac
}

scale_to() {
  local d=$1 n=$2 seconds=${3:-$POD_WAIT_SECONDS} selector=${4:-$DEPLOYMENT_LABEL=$1} db=${5:-dispatch} at=${6:-} deadline pods mark_n=$2
  copy_is_ours "deployment $d" ||
    die "refusing to scale deployment $d to $n in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  case $d in "${P}listener" | "${P}dispatch-listener") mark_n=0 ;; esac
  copy_server_change "$db" "$at" "$mark_n" kube scale deployment "$d" --replicas "$n" >/dev/null ||
    die "kubectl could not scale deployment $d to $n"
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

wait_dispatch_healthy() {
  local seconds=${1:-180} healthy pods pod="" body=""
  local deadline=$((EPOCHSECONDS + seconds))
  while :; do
    pods=$(find_pods dispatch) || pods=""
    healthy=$pods
    for pod in $pods; do
      body=$(kube exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/healthz 2>/dev/null) || body=""
      jq -e '.ok and .nats' <<<"$body" >/dev/null 2>&1 || {
        healthy=""
        break
      }
    done
    if [ -n "$healthy" ]; then
      HEALTHZ=$body
      return 0
    fi
    ((EPOCHSECONDS < deadline)) || die "Dispatch's /healthz did not report ok and nats on each running pod within $seconds s (last answer: ${body:-none}, of ${pod:-no pod}); kubectl -n $NS exec deployment/${P}dispatch -c envoy-dispatch -- ${SERVER_LOG_READ[*]} says why"
    sleep 3
  done
}

wait_notification_stream() {
  local deadline=$((EPOCHSECONDS + 180)) given_pod=${NATS_BOX_POD:-} NATS_BOX_POD
  while :; do
    NATS_BOX_POD=$given_pod
    if [ -z "$NATS_BOX_POD" ]; then
      NATS_BOX_POD=$(find_pod nats-box) || die "kubectl could not list the nats-box pod"
      [ -n "$NATS_BOX_POD" ] || die "no running nats-box pod in $NS"
    fi
    nats_box stream info ENVOY_NOTIFICATIONS --json >/dev/null 2>&1 && return 0
    ((EPOCHSECONDS < deadline)) ||
      die "JetStream did not report ENVOY_NOTIFICATIONS within 180 s; kubectl -n $NS exec deployment/${P}listener -c envoy-listener -- ${SERVER_LOG_READ[*]} says why"
    sleep 3
  done
}

bus_allow_batched() {
  state_is '.bus_allow_batched // false' || return 0
  local info got
  nats_box stream edit ENVOY_NOTIFICATIONS --allow-fast --force >/dev/null ||
    die "--bus-allow-batched: nats stream edit ENVOY_NOTIFICATIONS --allow-fast failed through nats-box, so the run stops before any load"
  info=$(nats_box stream info ENVOY_NOTIFICATIONS --json) ||
    die "--bus-allow-batched: reading ENVOY_NOTIFICATIONS back through nats-box failed, so the run stops before any load"
  got=$(jq -r '.config.allow_batched | if . == null then "absent" else tostring end' <<<"$info")
  [ "$got" = true ] ||
    die "--bus-allow-batched: ENVOY_NOTIFICATIONS reads back allow_batched $got after nats stream edit --allow-fast, so the run stops before any load"
  state_set '.bus_allow_batched_set = true'
  note "ENVOY_NOTIFICATIONS takes fast batch publishes: allow_batched read back true after nats stream edit --allow-fast (allow_atomic $(jq -r '.config.allow_atomic | if . == null then "absent" else tostring end' <<<"$info"))"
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
  local log=$RUN_DIR/logs/$1.log what=$2 pf port="" deadline rc=0
  shift 2
  copy_is_ours "the copy's NATS" ||
    die "refusing to create $what in the copy's NATS in $NS: the lock does not give this run that NATS (above)"
  [ -x "$FIXTUREBUCKETS" ] || die "no fixturebuckets at $FIXTUREBUCKETS; cluster.sh up builds it"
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
  "$FIXTUREBUCKETS" -url "nats://127.0.0.1:$port" -replicas 3 "$@" >>"$log" 2>&1 || rc=$?
  kill "$pf" 2>/dev/null || true
  wait "$pf" 2>/dev/null || true
  ((rc == 0)) || die "fixturebuckets could not create $what in the copy's NATS on 3 replicas: $(tail -n 3 "$log" | tr '\n' ' ')"
  note "the copy's NATS holds $what, on 3 replicas (fixturebuckets through a port-forward of svc/nats)"
}

listener_start() {
  nats_provision nats-provision "the KV buckets a listener copies" -private-projects
  scale_to "${P}listener" 1
  scale_to "${P}dispatch-listener" 1
  wait_notification_stream
  bus_allow_batched
}

start_copy() {
  listener_start
  dispatch_start
  check_stream_replicas
}

stop_copy() {
  dispatch_stop
  scale_to "${P}dispatch-listener" 0 "" "$ROLE_LABEL=dispatch-listener"
  scale_to "${P}listener" 0 "" "$ROLE_LABEL=listener"
}

dispatch_listener_roll() {
  copy_is_ours "deployment ${P}dispatch-listener" ||
    die "refusing to roll deployment ${P}dispatch-listener in $NS: the lock does not give this run that deployment (above), and rolling it would replace another run's copy under it"
  MANIFEST_OVERRIDES=(DISPATCH_LISTENER_REPLICAS=1)
  apply_manifest dispatch-listener.yaml
  MANIFEST_OVERRIDES=()
  kube_for 960 rollout status "deployment/${P}dispatch-listener" --timeout=900s >/dev/null ||
    die "deployment ${P}dispatch-listener did not finish rolling to $(state .images.dispatch) within 900 s (kubectl -n $NS describe deployment ${P}dispatch-listener says why)"
  note "deployment ${P}dispatch-listener rolled to $(state .images.dispatch), its one pod replaced (Recreate)"
}

dispatch_count() { deployments_jq 'deployments | length'; }

dispatch_replicas() { deployments_jq 'deployments[] | "\(.name) \(.replicas)"'; }

dispatch_servers() { deployments_jq '[deployments[].replicas] | add'; }

dispatch_roll_order() { deployments_jq 'deployments | to_entries | sort_by(.value | serves_api) | .[].key'; }

several_servers_refuse() {
  local n
  n=$(deployments_jq 'if (.layout // "all") == "all" then deployments[0].replicas else 1 end') || die "$1: reading the run's Dispatch servers from state.json failed"
  [ "$n" = 1 ] || die "$1: run $RUN has $n Dispatch servers, and $2; bring the copy up with --dispatch-replicas 1"
}

apply_dispatch_one() {
  local i=$1 values=() text replicas name start_replicas=0
  # shellcheck disable=SC2016 # $i is jq's variable
  text=$(deployments_jq 'deployments[$i] | (.name, .replicas, dispatch_values)' --argjson i "$i") ||
    die "reading the values of the run's Dispatch Deployment $i from state.json failed"
  mapfile -t values <<<"$text"
  name=${values[0]} replicas=${values[1]}
  values=("${values[@]:2}")
  if [ "${2:-}" = current ]; then
    values+=("DISPATCH_REPLICAS=$replicas")
    start_replicas=$replicas
  fi
  text=$(sql_proxy_values servers) || die "reading the run's Auth Proxy from state.json failed"
  [ -z "$text" ] || mapfile -t -O "${#values[@]}" values <<<"$text"
  MANIFEST_OVERRIDES=("${values[@]}")
  copy_server_change dispatch "" "$start_replicas" apply_manifest dispatch.yaml
  MANIFEST_OVERRIDES=()
  dispatch_env_set "$name"
}

dispatch_env_set() {
  local pairs=() text
  # shellcheck disable=SC2016
  text=$(jq -r --argjson o "$(prewarm_settings_json "$PREWARM_SET")" '(.dispatch_env // {}) + $o | to_entries[] | "\(.key)=\(.value)"' "$STATE") ||
    die "reading dispatch_env from state.json failed"
  [ -n "$text" ] || return 0
  mapfile -t pairs <<<"$text"
  note "deployment $1: setting the run's --dispatch-env${PREWARM_SET:+ and the settings of the running prewarm step} before it serves (${pairs[*]})"
  kube set env "deployment/$1" "${pairs[@]}" >/dev/null || die "kubectl could not set the run's --dispatch-env on deployment $1"
}

dispatch_env_split() {
  local flag pair key var json
  REST_ARGS=() DISPATCH_ENV_JSON='{}' PRODUCTION_ENV_JSON='{}'
  while [ $# -gt 0 ]; do
    if [ "$1" != --dispatch-env ] && [ "$1" != --production-env ]; then
      REST_ARGS+=("$1")
      shift
      continue
    fi
    flag=$1 var=DISPATCH_ENV_JSON
    [ "$flag" = --dispatch-env ] || var=PRODUCTION_ENV_JSON
    [ $# -ge 2 ] || die "$CMD: $flag needs a value: NAME=VALUE"
    pair=$2 key=${2%%=*}
    shift 2
    [[ $pair == *=* && $key =~ $DISPATCH_ENV_NAME_RE && $pair != *$'\n'* ]] ||
      die "$CMD: $flag '$pair' is not NAME=VALUE, NAME of upper-case letters, digits and '_' and not starting with a digit, VALUE on one line"
    # shellcheck disable=SC2016
    jq -e --arg k "$key" 'has($k) | not' <<<"${!var}" >/dev/null || die "$CMD: $flag names $key twice; give each name once"
    # shellcheck disable=SC2016
    json=$(jq -c --arg k "$key" --arg v "${pair#*=}" '. + {($k): $v}' <<<"${!var}") || die "$CMD: recording $flag $key failed"
    printf -v "$var" '%s' "$json"
  done
  # shellcheck disable=SC2016
  key=$(jq -rn --argjson d "$DISPATCH_ENV_JSON" --argjson p "$PRODUCTION_ENV_JSON" '[$d | keys[] | select(in($p))][0] // empty') ||
    die "$CMD: comparing --dispatch-env with --production-env failed"
  [ -z "$key" ] || die "$CMD: --dispatch-env and --production-env both name $key; give it once"
  dispatch_env_compatible "$(jq -c --argjson p "$PRODUCTION_ENV_JSON" '. + $p' <<<"$DISPATCH_ENV_JSON")" "$CMD"
}

dispatch_env_compatible() {
  jq -e '(.DISPATCH_VERSION_PASS // "off") == "off"' <<<"$1" >/dev/null ||
    die "$2: DISPATCH_VERSION_PASS may only be off, as production sets it: the version pass would write to the copy's stored versions while the run measures it. Every server whose build lists the setting gets off, so leave it out"
  if jq -e '.DISPATCH_MEANING_VECTOR_ARMS == "on" and ((.DISPATCH_SEARCH_HEDGE_AFTER // "") | length > 0)' <<<"$1" >/dev/null; then
    die "$2: DISPATCH_MEANING_VECTOR_ARMS=on cannot be combined with DISPATCH_SEARCH_HEDGE_AFTER; unset the hedge or turn the arms off"
  fi
}

given_settings() {
  jq -cn --argjson d "$DISPATCH_ENV_JSON" --argjson p "$PRODUCTION_ENV_JSON" --argjson s "${1:-null}" '$d + $p + $s'
}

run_settings() { jq -c '((.production_env // {}) | map_values(.value)) + (.dispatch_env // {})' "$STATE"; }

file_search_of() { jq -rs 'if length == 1 and (.[0] | type) == "object" then .[0].file_search // "" else error("not one JSON object") end'; }

file_search_fits() {
  local what=$1 settings=$2 record=${3:-} give=${4:-give} given value=all
  given=$(jq -r '.DISPATCH_FILE_SEARCH // "unset"' <<<"$settings") || die "$what: reading the servers' DISPATCH_FILE_SEARCH failed"
  if [ -n "$record" ]; then
    value=$(file_search_of <"$record" 2>/dev/null) ||
      die "$what: the copy's record is not one JSON object, so whether its servers need DISPATCH_FILE_SEARCH=all is unknown; give the copy.json of a finished copy"
  elif [ "$given" = unset ]; then
    return 0
  fi
  [ "$value" = all ] && [ "$given" != all ] || return 0
  die "$what: the copy's record has file_search all, and the servers' DISPATCH_FILE_SEARCH is $given: at off, its default, a server takes the row of each file that changes out of search_items, and the copy is no longer what its record says; $give --dispatch-env DISPATCH_FILE_SEARCH=all (--production-env, for a build that may not have the setting)"
}

copy_file_search_set() {
  local value d
  value=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | file_search_of) ||
    die "copy: reading file_search from $COPY_DIR/copy.json in the runner failed; no server was started"
  [ "$value" = all ] && ! state_is '.dispatch_env.DISPATCH_FILE_SEARCH == "all"' || return 0
  if state_is '.file_search_in_build // false'; then
    note "copy: copy.json has file_search all, so the copy's servers take DISPATCH_FILE_SEARCH=all"
    state_set '.dispatch_env.DISPATCH_FILE_SEARCH = "all"'
    for d in $(dispatch_replicas | cut -d' ' -f1); do dispatch_env_set "$d"; done
  else
    note "copy: copy.json has file_search all, and the build lists no DISPATCH_FILE_SEARCH, so its servers run without it"
    # shellcheck disable=SC2016 # $w is jq's variable
    state_set '.production_env.DISPATCH_FILE_SEARCH = {value: "all", set: false, why: $w}' \
      --arg w "the build $(state .images.dispatch) lists no DISPATCH_FILE_SEARCH in its envoy-dispatch settings, so no pod of the run carries it"
  fi
}

production_env_place() {
  local record listed line
  listed=$(grep -c . <<<"$BUILD_SETTINGS") || true
  # shellcheck disable=SC2016 # $e, $l, $n and $i are jq's variables
  record=$(jq -cn --argjson e "$PRODUCTION_ENV_JSON" --arg l "$BUILD_SETTINGS" --arg n "$listed" --arg i "$1" '($l | split("\n")) as $listed
    | $e | with_entries(.key as $k | .value = ({value: .value} + if any($listed[]; . == $k) then {set: true} else {set: false,
      why: "the build \($i) lists no \($k) among the \($n) settings of its envoy-dispatch settings, so no pod of the run carries it"} end))') ||
    die "$CMD: recording the run's --production-env failed"
  # shellcheck disable=SC2016 # $r and $l are jq's variables
  state_set '.production_env = $r | .dispatch_env = (.dispatch_env // {}) + ($r | with_entries(select(.value.set) | .value |= .value))
    | .index_upkeep_in_build = ($l | split("\n") | any(. == "DISPATCH_INDEX_UPKEEP_TABLES"))
    | .file_search_in_build = ($l | split("\n") | any(. == "DISPATCH_FILE_SEARCH"))' --argjson r "$record" --arg l "$BUILD_SETTINGS"
  while IFS= read -r line; do
    [ -z "$line" ] || note "$CMD: $line"
  done < <(jq -r 'to_entries[] | select(.value.set | not) | "--production-env \(.key) is not set: \(.value.why)"' <<<"$record")
}

apply_runner() {
  local text
  text=$(sql_proxy_values driver) || die "reading the run's Auth Proxy from state.json failed"
  [ -z "$text" ] || mapfile -t MANIFEST_OVERRIDES <<<"$text"
  apply_manifest runner.yaml create -f -
  MANIFEST_OVERRIDES=()
}

apply_dispatch() {
  local i n
  n=$(dispatch_count)
  for ((i = 0; i < n; i++)); do apply_dispatch_one "$i"; done
}

dispatch_stop() {
  local d
  for d in $(dispatch_replicas | cut -d' ' -f1); do scale_to "$d" 0; done
}

dispatch_start() {
  local lines=() line text
  session_list_drop
  text=$(dispatch_replicas) || die "reading the run's Dispatch Deployments from state.json failed"
  mapfile -t lines <<<"$text"
  if state_is '.migrate_step // false'; then
    if state_is '.migrate_job != false'; then
      migrate_job_run "${P}dispatch" || die "$MIGRATE_ERROR"
    else
      migrate_job_skipped dispatch "the build's servers" || die "$MIGRATE_ERROR"
    fi
    if copy_image_migrated dispatch; then copy_resume_fill; fi
    for line in "${lines[@]}"; do dispatch_scale_ready "${line% *}" "${line#* }"; done
    [ "$MIGRATE_JOB" = null ] || migrate_order_note
  else
    for line in "${lines[@]}"; do scale_to "${line% *}" "${line#* }"; done
    wait_dispatch_healthy
  fi
}

migrate_order_note() {
  local pods
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json 2>/dev/null |
    jq -r '[.items[] | select(.metadata.deletionTimestamp == null) | "\(.metadata.name) \(.status.startTime // "not started")"] | join(", ")') ||
    pods="unread (kubectl get pods failed)"
  note "migrate step: the Job $(jq -r .name <<<"$MIGRATE_JOB") completed at $(jq -r .completed_at <<<"$MIGRATE_JOB"); the build's server pods started at: ${pods:-none}"
}

dispatch_scale_ready() {
  local d=$1 n=$2 body
  copy_is_ours "deployment $d" ||
    die "refusing to scale deployment $d to $n in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  copy_server_change dispatch "" "$n" kube scale deployment "$d" --replicas "$n" >/dev/null ||
    die "kubectl could not scale deployment $d to $n"
  if ! kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/$d" --timeout="${POD_WAIT_SECONDS}s" >/dev/null; then
    body=$(readyz_of "$d")
    die "deployment $d: its pods were not ready on /readyz within $POD_WAIT_SECONDS s; /readyz answers ${body:-nothing} (kubectl -n $NS describe deployment $d says more)"
  fi
  note "deployment $d: $n pod(s) ready on /readyz: $(readyz_of "$d")"
}

readyz_of() {
  local pod
  pod=$(kube get pods -l "$RUN_LABEL=$RUN,$DEPLOYMENT_LABEL=$1" -o json 2>/dev/null |
    jq -r --arg l "$DEPLOYMENT_LABEL" --arg d "$1" '[.items[] | select(.metadata.deletionTimestamp == null and .metadata.labels[$l] == $d) | .metadata.name][0] // empty') || pod=""
  [ -n "$pod" ] || return 0
  kube_read exec "$pod" -c envoy-dispatch -- curl -sS --max-time 5 http://127.0.0.1:8766/readyz 2>/dev/null | tr -d '\n' || true
}

JOB_END_JQ='[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty'

# migrate_pod_ended JOB: the exit status and the termination message of JOB's container that ended last.
migrate_pod_ended() {
  kube_read get pods -l "job-name=$1" -o json 2>/dev/null |
    jq -r '[.items[].status.containerStatuses[]? | .lastState.terminated, .state.terminated | select(. != null)]
      | sort_by(.finishedAt // "") | last // empty | "\(.exitCode) \(.message // "")"' 2>/dev/null || true
}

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

migrate_probe_result() {
  local image=$1 deadline cond="" out log listed settings why values
  deadline=$(($(now) + MIGRATE_PROBE_SECONDS))
  while :; do
    cond=$(kube_read get job "${P}migrate-probe" -o json 2>/dev/null | jq -r "$JOB_END_JQ" 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    (($(now) < deadline)) ||
      die "the probe of $image (Job ${P}migrate-probe) did not end within $MIGRATE_PROBE_SECONDS s; kubectl -n $NS describe job ${P}migrate-probe says why"
    sleep 3
  done
  out=$(kube_read logs "job/${P}migrate-probe" 2>&1) || true
  log=$(grep -v '^setting ' <<<"$out" | tail -n 20) || true
  if [ "$cond" = Complete ] && [[ $log == *"Usage: envoy-dispatch migrate"* ]]; then
    MIGRATE_CARRIES=true
    note "the image $image carries envoy-dispatch migrate: its servers start only after its migrate step, and are waited for on /readyz"
  elif [[ $log == *'unknown subcommand "migrate"'* ]]; then
    MIGRATE_CARRIES=false
    note "the image $image carries no envoy-dispatch migrate: no migrate step runs for it, and its servers migrate at boot and are waited for on /healthz"
  else
    die "the probe of $image (Job ${P}migrate-probe) ended $cond with neither migrate's usage nor a refusal of migrate; its log: $(tr '\n' ' ' <<<"$log")"
  fi
  listed=$(grep -c '^setting ' <<<"$out") || true
  settings=$(sed -n 's/^settings: exit \([0-9][0-9]*\)$/\1/p' <<<"$out")
  why=$(sed -n '/^settings: exit /d; s/^settings: //p' <<<"$out" | tr '\n' ' ')
  why=${why% }
  PROBE_SETTINGS=null
  if [ "$settings" = 0 ] && ((listed > 0)); then
    PROBE_SETTINGS=$(sed -n 's/^setting //p' <<<"$out" | jq -Rsc 'split("\n") | map(select(. != ""))')
    BUILD_SETTINGS=$(sed -n 's/^setting \([A-Z][A-Z0-9_]*\)$/\1/p' <<<"$out")
  elif [ -n "$settings" ] && [ "$settings" != 0 ] && [[ $why == *'unknown subcommand "settings"'* ]]; then
    BUILD_SETTINGS=""
    note "the image $image refuses envoy-dispatch settings as an unknown subcommand, so it is a build from before the settings table: its pods and migrate Jobs run without each setting that the table decides"
  elif [ "$settings" = 0 ]; then
    die "the probe of $image (Job ${P}migrate-probe): envoy-dispatch settings exited 0 and listed no setting, so which settings the build defines is unknown, and none of its servers or Jobs is rendered"
  elif [ -n "$settings" ]; then
    die "the probe of $image (Job ${P}migrate-probe): envoy-dispatch settings exited $settings: ${why:-it printed nothing}, so which settings the build defines is unknown, and none of its servers or Jobs is rendered"
  else
    die "the probe of $image (Job ${P}migrate-probe): its log holds no end of envoy-dispatch settings ('settings: exit <status>'), so which settings the build defines is unknown, and none of its servers or Jobs is rendered; its log: $(tr '\n' ' ' <<<"$log")"
  fi
  values=$(listed_values "$PROBE_SETTINGS") || die "the probe of $image: reading state.json for the settings that its build lists failed, so none of its servers or Jobs is rendered"
  mapfile -t PROBE_VALUES <<<"$values"
  kube delete job "${P}migrate-probe" --ignore-not-found --cascade=foreground --wait=false >/dev/null ||
    note "deleting the Job ${P}migrate-probe failed; down deletes it with the run"
  # up reads the first build's table itself (layout_settings_check), for the roles and the pools at once.
  ! state_is '.layout == "split" and .migrate_step != null' || grep -qx DISPATCH_ROLES <<<"$BUILD_SETTINGS" ||
    die "the image $image lists no DISPATCH_ROLES in its envoy-dispatch settings, so each server of --layout split would run every role and say nothing of it; none is started. Bring the copy up with --layout all --dispatch-replicas N, or on a build that has the roles"
}

# The rows that migrate looks up one after the other, read into the memory of a copy of production
# first: read from a disk that no cache holds, they reach the time limit that a build gives those
# reads. Migrate can pass without it, so nothing here stops the step. While a replay runs they are
# left out: migrate's own reads are part of the release that it measures, and these are not.
migrate_warm() {
  local name=$1 job=migrate-warm-$1 at="DSN_DBNAME=dispatch"$'\n' kv script started rc="" why
  shift
  state_is '.restore.kind != "seed" and (.restore != null or .database == "cloudsql")' || return 0
  if [ -n "$REPLAY_RUNS" ]; then
    note "migrate step: a replay runs, so $job does not read the rows that migrate looks up into memory first"
    # shellcheck disable=SC2016 # $n is jq's variable
    state_set 'del(.migrate_warms[$n])' --arg n "$name"
    return 0
  fi
  for kv in "$@"; do
    case $kv in DSN_DBNAME=* | DSN_HOST=* | DSN_PORT=*) at+=$kv$'\n' ;; esac
  done
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  script=$(printf '# %s\n%s%s\n/work/loadgen warm-migrate -pg-file "$f"\n' "$job" "$at" "$COPY_DSN_ENV_PREFIX")
  note "migrate step: reading the rows that migrate looks up into the copy's memory (loadgen warm-migrate, the runner job $job), for at most $MIGRATE_WARM_SECONDS s"
  started=$(utc_ms)
  if (runner_start "$job" setsid sh -c "$script" sh); then rc=$(runner_wait "$job" "$MIGRATE_WARM_SECONDS") || rc=""; fi
  # shellcheck disable=SC2016 # $n, $s, $t and $e are jq's variables
  state_set '.migrate_warms[$n] = {started_at: $s, ended_at: $t, exit: (if $e == "" then null else ($e | tonumber? // $e) end)}' \
    --arg n "$name" --arg s "$started" --arg t "$(utc_ms)" --arg e "$rc"
  why="ended with ${rc:-no exit status}"
  [ "$rc" != timeout ] || why="passed its limit of $MIGRATE_WARM_SECONDS s and was stopped"
  [ "$rc" = 0 ] || note "migrate step: $job $why, so not every row that migrate looks up may be in memory; migrate runs all the same. Its log is $RUN_DIR/logs/$job.log"
}

# The migrate step of a build: its image's own Job. Where --migrate-image is set and that Job failed
# at the time limit its build gives the reads of the object pass, or nobody could read its last
# result, which can be that limit, a Job of that image does the work, and the build's own Job then
# runs again, since a server waits for the receipts and the dashboard that only its own build
# writes. Any other error stops the step. The three share one deadline.
migrate_job_run() {
  local name=$1 fallback="" seconds end job left first why image=()
  shift
  seconds=$(state ".migrate_deadline_seconds // $MIGRATE_DEADLINE_SECONDS") || die "migrate step: reading the run's migrate deadline from state.json failed"
  if [[ " $*" != *" ENVOY_IMAGE="* ]]; then
    fallback=$(state '.migrate_image // empty') || die "migrate step: reading --migrate-image from state.json failed"
  fi
  # shellcheck disable=SC2016 # $n is jq's variable
  [ -z "$fallback" ] || state_set 'del(.migrate_jobs["migrate-image-" + $n], .migrate_jobs["migrate-again-" + $n])' --arg n "$name"
  migrate_warm "$name" "$@"
  end=$(($(now) + seconds))
  ! migrate_job_one "migrate-$name" "$name" "$seconds" "$@" || return 0
  [ -n "$fallback" ] || return 1
  case $MIGRATE_CLASS in
    object-read-limit) why="that is the time limit of the build's own object reads" ;;
    result-lost) why="nobody could read that Job's last result, which can be the time limit of the build's own object reads" ;;
    *) return 1 ;;
  esac
  first=$MIGRATE_ERROR
  note "$first"
  note "migrate step: $why, so a Job of $fallback (--migrate-image) runs, and then the build's own again"
  for job in image again; do
    image=()
    [ "$job" = again ] || image=("ENVOY_IMAGE=$fallback")
    left=$((end - $(now)))
    if ((left < MIGRATE_DEADLINE_MIN_SECONDS)); then
      MIGRATE_ERROR="$first; the step's deadline of $seconds s leaves the Job migrate-$job-$name $left s, less than $MIGRATE_DEADLINE_MIN_SECONDS"
      return 1
    fi
    migrate_job_one "migrate-$job-$name" "$name" "$left" "$@" "${image[@]}" || return 1
  done
}

migrate_job_skipped() {
  local db=$1 servers=$2 commit=${3:-} read=psql_at table="" held="" rc=0
  MIGRATE_ERROR=""
  [ -n "$commit" ] || commit=$(state .dispatch_commit) || die "migrate step: reading the run's commit from state.json failed"
  note "migrate step: up --no-migrate-job, so no migrate Job runs and $servers start on the database as it is"
  if state_is '.database == "cloudsql"'; then
    sql_pod_up "migrate step: the build's receipts"
    read=sql_pod_read
  fi
  table=$("$read" "$db" "select to_regclass('public.release_pass_receipts') is not null") || rc=$?
  [ "$rc$table" != 0t ] || held=$("$read" "$db" "select exists (select from public.release_pass_receipts where build = '$commit')") || rc=$?
  [ "$read" = psql_at ] || restore_delete
  case $rc$table$held in
    0f | 0tt) return 0 ;;
    0tf) MIGRATE_ERROR="no server started, since release_pass_receipts of database $db holds no receipt of the build $commit, and $servers would wait on /readyz for one that nothing writes. Leave out --no-migrate-job: the build's migrate step writes its receipts, even when no migration is owed" ;;
    *) MIGRATE_ERROR="no server started, since reading release_pass_receipts of database $db for the build $commit failed (exit $rc, answer '$table$held'; what it said is $(message_place)), so whether $servers can become ready under --no-migrate-job is not known" ;;
  esac
  return 1
}

migrate_job_one() {
  local job=$1 name=$2 seconds=$3 log=$RUN_DIR/logs/$1.log image values=() text manifest kv deadline body="" cond="" why msg="" seen said="" kept logs_read=false
  local class exited="" failed="" ended
  shift 3
  image=$(state .images.dispatch) || die "migrate step: reading the run's image from state.json failed"
  for kv in "$@"; do [[ $kv != ENVOY_IMAGE=* ]] || image=${kv#*=}; done
  MIGRATE_JOB=null MIGRATE_ERROR="" MIGRATE_CLASS=""
  copy_is_ours "the Job $job" ||
    die "refusing to create the Job $job in $NS: the lock does not give this run the copy (above)"
  kube delete job "$job" --ignore-not-found --cascade=foreground --wait=true >/dev/null ||
    die "kubectl could not delete the earlier Job $job"
  text=$(manifest_values) || die "migrate step: reading state.json's values for the Job $job failed"
  mapfile -t values <<<"$text"
  manifest=$(render_manifest "$MANIFESTS/dispatch-migrate.yaml" "MIGRATE_NAME=$job" "MIGRATE_DEADLINE=$seconds" \
    "DISPATCH_NAME=$name" "ENVOY_IMAGE=$image" "$@" "${values[@]}") ||
    die "migrate step: rendering manifests/dispatch-migrate.yaml for the Job $job failed (above), so no Job was created"
  kube create -f - <<<"$manifest" >/dev/null || die "kubectl could not create the Job $job"
  note "migrate step: the Job $job runs envoy-dispatch migrate of $image, with activeDeadlineSeconds $seconds; no server of it starts until it completes"
  deadline=$(($(now) + seconds + MIGRATE_WAIT_SLACK_SECONDS))
  while :; do
    cond=""
    if body=$(kube_read get job "$job" -o json 2>/dev/null); then
      cond=$(jq -r "$JOB_END_JQ" <<<"$body" 2>/dev/null) || cond=""
    fi
    [ -z "$cond" ] || break
    (($(now) < deadline)) || break
    seen=$(migrate_pod_ended "$job")
    [ -z "$seen" ] || said=$seen
    ! kube_for 60 exec "job/$job" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" >"$log.new" 2>/dev/null || { mv -- "$log.new" "$log" && logs_read=true; }
    sleep 3
  done
  rm -f -- "$log.new"
  $logs_read || echo 'kubectl gave no log of the Job' >"$log" || note "migrate step: writing $log failed"
  migrate_job_record "$job" "${job#migrate-}" "$image" "$seconds" "$cond" "$body" "$log" "$logs_read"
  case $cond in
    Complete)
      MIGRATE_JOB=$(jq -c --arg n "$job" '{name: $n, completed_at: .status.completionTime}' <<<"$body") ||
        die "migrate step: the Job $job completed, and reading its completion time from kubectl's answer failed"
      note "migrate step: the Job $job completed at $(jq -r .completed_at <<<"$MIGRATE_JOB")"
      if state_is '.restore.dump_prefix != null'; then
        local database=dispatch host port
        host=$(state '.cloudsql.host // "incluster"') port=$(state '.cloudsql.port // "5432"')
        for kv in "$@"; do
          case $kv in
            DSN_DBNAME=*) database=${kv#*=} ;;
            DSN_HOST=*) host=${kv#*=} ;;
            DSN_PORT=*) port=${kv#*=} ;;
          esac
        done
        state_set '.image_migrations[$db] = {host: $host, port: $port, image: $image, job: $job}' \
          --arg db "$database" --arg host "$host" --arg port "$port" --arg image "$image" --argjson job "$MIGRATE_JOB"
      fi
      return 0
      ;;
    Failed) why=failed ;;
    *) why="did not end within $((seconds + MIGRATE_WAIT_SLACK_SECONDS)) s" ;;
  esac
  seen=$(migrate_pod_ended "$job")
  [ -z "$seen" ] || said=$seen
  exited=${said%% *} msg=${said#* }
  kept=$(grep -m1 '^loadgen server-log: ' <<<"$msg") || kept=""
  if $logs_read && [[ ! $msg =~ $MIGRATE_RESULT_RE ]]; then msg=$(tail -n 1 -- "$log"); fi
  if [[ $msg =~ $MIGRATE_RESULT_RE ]]; then exited=${BASH_REMATCH[1]} failed=${BASH_REMATCH[3]}; else msg=""; fi
  $logs_read || printf 'The last result read from its container: %s\n' "${msg:-none was read}" >>"$log" ||
    note "migrate step: writing the last result of the Job to $log failed"
  if [ "$cond" != Failed ]; then
    class=unended
  elif jq -e 'any(.status.conditions[]?; .reason == "DeadlineExceeded")' <<<"$body" >/dev/null; then
    class=job-deadline
  elif [ -z "$msg" ]; then
    class=result-lost
  elif [[ $msg == *", object-read-limit" ]]; then
    class=object-read-limit
  else
    class=$(failure_class <<<"$msg")
  fi
  MIGRATE_CLASS=$class
  # shellcheck disable=SC2016 # $j and $e are jq's variables
  state_set '.migrate_jobs[$j].error = $e' --arg j "$job" --arg e "${msg:-the result of the command was not read}"
  ended=$(jq -r --arg j "$job" '.migrate_jobs[$j].ended_at // "no read time"' "$STATE") || ended="no read time"
  MIGRATE_ERROR="the migrate step failed: the Job $job of $image $why: class $class, exit ${exited:-unread}, ended at $ended${failed:+, in step $failed}${kept:+; $kept}; its log is $log"
  return 1
}

utc_seconds() { [ -n "$1" ] && date -u -d "$1" +%s.%N 2>/dev/null; }

migrate_pass_json() {
  local log=$1 job_start=$2 logs_read=$3 found from from_line at rows a b sep=$'\x1f'
  if ! $logs_read; then
    jq -nc '{state: "unread", why: "kubectl gave no log of the Job"}'
    return
  fi
  found=$(awk -v pass="$MIGRATE_PASS_LINE" -v earlier="$(IFS='|'; echo "${MIGRATE_EARLIER_PASS_LINES[*]}")" -v sep="$sep" '
    BEGIN { n = split(earlier, e, "|") }
    /^migrate attempt [0-9]+: started / && $3 != "1:" { from = $5; line = "the start of attempt " ($3 + 0) }
    {
      t = ""
      if (match($0, /(^| )time=[^ ]+/)) { t = substr($0, RSTART, RLENGTH); sub(/^ ?time=/, "", t) }
      for (i = 1; i <= n; i++) if (index($0, "msg=\"" e[i] "\"")) { from = t; line = e[i] }
      if (index($0, "msg=\"" pass "\"")) {
        rows = ""
        if (match($0, / rows=[0-9]+/)) rows = substr($0, RSTART + 6, RLENGTH - 6)
        print t sep rows sep from sep line
        exit
      }
    }' "$log") || found=""
  if [ -z "$found" ] && ! tail -n 1 -- "$log" | grep -qE -- "$MIGRATE_RESULT_RE"; then
    jq -nc '{state: "unread", why: "the log of the Job holds no result of its command"}'
    return
  fi
  if [ -z "$found" ]; then
    jq -nc '{state: "skipped"}'
    return
  fi
  IFS=$sep read -r at rows from from_line <<<"$found"
  [ -n "$from" ] || from=$job_start from_line="the Job's start"
  if ! b=$(utc_seconds "$at") || ! a=$(utc_seconds "$from"); then
    # shellcheck disable=SC2016 # $at and $from are jq's variables
    jq -nc --arg at "$at" --arg from "$from" '{state: "unread", why: "the pass logged its line, and its time (\($at)) or the time it is counted from (\($from)) is no time date reads"}'
    return
  fi
  # shellcheck disable=SC2016 # $at, $from, $line, $rows and $s are jq's variables
  jq -nc --arg at "$at" --arg from "$from" --arg line "$from_line" --arg rows "$rows" --arg s "$(awk -v a="$a" -v b="$b" 'BEGIN { printf "%.3f", b - a }')" \
    '{state: "ran", rows: (if $rows == "" then null else ($rows | tonumber) end), from: $from, from_line: $line, at: $at, seconds: ($s | tonumber)}'
}

migrate_job_record() {
  local job=$1 name=$2 image=$3 deadline=$4 cond=$5 body=$6 log=$7 logs_read=$8 started ended="" seconds="" pass a b
  started=$(jq -r '.status.startTime // empty' <<<"$body" 2>/dev/null) || started=""
  case $cond in
    Complete) ended=$(jq -r '.status.completionTime // empty' <<<"$body" 2>/dev/null) || ended="" ;;
    Failed) ended=$(jq -r '[.status.conditions[]? | select(.type == "Failed" and .status == "True") | .lastTransitionTime][0] // empty' <<<"$body" 2>/dev/null) || ended="" ;;
  esac
  if a=$(utc_seconds "$started") && b=$(utc_seconds "$ended"); then
    seconds=$(awk -v a="$a" -v b="$b" 'BEGIN { printf "%.3f", b - a }')
  fi
  pass=$(migrate_pass_json "$log" "$started" "$logs_read")
  # shellcheck disable=SC2016 # $j, $d, $i, $dl, $s, $e, $n, $sec, $l and $p are jq's variables
  state_set '.migrate_jobs[$j] = {job: $j, deployment: $d, image: $i, deadline_seconds: ($dl | tonumber),
      started_at: (if $s == "" then null else $s end), ended_at: (if $e == "" then null else $e end), end: $n,
      seconds: (if $sec == "" then null else ($sec | tonumber) end), log: $l, task_run_starts_fill: $p}' \
    --arg j "$job" --arg d "$name" --arg i "$image" --arg dl "$deadline" --arg s "$started" --arg e "$ended" \
    --arg n "${cond:-unended}" --arg sec "$seconds" --arg l "${log##*/}" --argjson p "$pass"
  note "migrate step: the Job $job started at ${started:-an unread time} and ended ${ended:+at $ended }(${cond:-unended}${seconds:+, $seconds s}); its task-run-starts-fill pass: $(jq -r 'if .state == "ran" then "\(.seconds) s to \(.rows // "unread") rows, from \(.from_line) at \(.from) to its line at \(.at)" elif .state == "skipped" then "skipped, its log holds no line of it" else .why end' <<<"$pass"); its log is $log"
}

copy_migrate_stage() {
  local log
  mkdir -p -- "$RUN_DIR/stage-logs" || die "copy: making $RUN_DIR/stage-logs failed"
  for log in $(state '(.migrate_jobs // {})[] | select(.log_lost) | .log'); do
    note "copy: $log went with the pod that held this run before, so the copy's stage times keep that migrate Job without its log"
  done
  for log in $(state '(.migrate_jobs // {})[] | select(.log_lost | not) | .log'); do
    cp -- "$RUN_DIR/logs/$log" "$RUN_DIR/stage-logs/copy-$log" ||
      die "copy: keeping the migrate Job's log $log beside the copy's stage times failed"
    runner_exec mkdir -p "$STAGE_LOG_DIR" || die "copy: mkdir $STAGE_LOG_DIR in the runner failed"
    runner_put "$RUN_DIR/stage-logs/copy-$log" "$STAGE_LOG_DIR/copy-$log"
  done
  state_set '.copy.migrate_jobs = ((.migrate_jobs // {}) | map_values(.log = "copy-" + .log)) | .copy.migrate_warms = (.migrate_warms // {})'
}

dispatch_roll() {
  local i=$1 d body=""
  # shellcheck disable=SC2016 # $i is jq's variable
  d=$(deployments_jq 'deployments[$i].name' --argjson i "$i") || die "reading the name of the run's Dispatch Deployment $i from state.json failed"
  copy_is_ours "deployment $d" ||
    die "refusing to roll deployment $d in $NS: the lock does not give this run that deployment (above), and rolling it would replace another run's copy under it"
  apply_dispatch_one "$i" current
  if ! kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/$d" --timeout="${POD_WAIT_SECONDS}s" >/dev/null; then
    [ "$(state '.migrate_step // false')" != true ] || body=$(readyz_of "$d")
    die "deployment $d did not finish rolling to $(state .images.dispatch) within $POD_WAIT_SECONDS s${body:+; /readyz answers $body} (kubectl -n $NS describe deployment $d says why)"
  fi
  note "deployment $d rolled to $(state .images.dispatch), one pod at a time (RollingUpdate maxSurge 1 maxUnavailable 0); kubectl rollout history deployment/$d:"$'\n'"$(kube_read rollout history "deployment/$d" 2>&1 || true)"
}

# shellcheck disable=SC2016 # $at and $l are jq's variables
ROLLOUT_SNAPSHOT_JQ='{at: $at, pods: [.items[] | {pod: .metadata.name, deployment: (.metadata.labels[$l] // ""),
  image: ([.spec.containers[]? | select(.name == "envoy-dispatch") | .image][0] // ""), started_at: (.status.startTime // null),
  ready_at: ([.status.conditions[]? | select(.type == "Ready" and .status == "True") | .lastTransitionTime][0] // null),
  deleted_at: (.metadata.deletionTimestamp // null)}]}'

rollout_snapshot() {
  local pods
  pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json 2>/dev/null) || return 0
  jq -c --arg at "$(utc_now)" --arg l "$DEPLOYMENT_LABEL" "$ROLLOUT_SNAPSHOT_JQ" <<<"$pods" >>"$1" 2>/dev/null || true
}

rollout_watch_start() {
  : >"$1" || die "the roll's pod listings cannot be written to $1"
  rollout_snapshot "$1"
  (while kill -0 "$$" 2>/dev/null; do
    sleep 2
    rollout_snapshot "$1"
  done) &
  ROLLOUT_WATCHER=$!
}

rollout_watch_stop() {
  if [ -n "$ROLLOUT_WATCHER" ]; then
    kill "$ROLLOUT_WATCHER" 2>/dev/null || true
    wait "$ROLLOUT_WATCHER" 2>/dev/null || true
  fi
  ROLLOUT_WATCHER=""
  rollout_snapshot "$1"
}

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

dispatch_rollout() {
  local commit=$1 image=$2 record=$3 builds old_image old_commit order i stopped=""
  old_image=$(state .images.dispatch) || die "the roll to $image: reading the run's image from state.json failed"
  old_commit=$(state .dispatch_commit) || die "the roll to $image: reading the run's commit from state.json failed"
  # shellcheck disable=SC2016 # $a, $ac, $b and $bc are jq's variables
  builds=$(jq -nc --arg a "$old_image" --arg ac "$old_commit" --arg b "$image" --arg bc "$commit" '{($a): $ac, ($b): $bc}') ||
    die "the roll to $image: writing the map of the two builds' images failed"
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  rollout_watch_start "$record.pods"
  MIGRATE_JOB=null
  if "$MIGRATE_CARRIES"; then
    if state_is '.migrate_job != false'; then
      migrate_job_run "${P}dispatch" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on "${PROBE_VALUES[@]}" || stopped=1
    else
      migrate_job_skipped dispatch "the servers of $commit" "$commit" || stopped=1
    fi
    if [ -n "$stopped" ]; then
      rollout_watch_stop "$record.pods"
      rm -f -- "$record.pods" || note "the roll to $image: removing the pod listings $record.pods failed"
      return 1
    fi
  fi
  # shellcheck disable=SC2016 # $c, $i, $s and $t are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i | .migrate_step = $s | .settings_table = $t' \
    --arg c "$commit" --arg i "$image" --argjson s "$MIGRATE_CARRIES" --argjson t "$PROBE_SETTINGS"
  dispatch_listener_roll
  order=$(dispatch_roll_order) || die "the roll to $image: reading the order of the run's Dispatch Deployments from state.json failed"
  for i in $order; do dispatch_roll "$i"; done
  rollout_watch_stop "$record.pods"
  rollout_json "$record.pods" "$MIGRATE_JOB" "$builds" >"$record" || die "the roll to $image: writing $record from the roll's pod listings failed"
  rm -f -- "$record.pods" || note "the roll to $image: removing the pod listings $record.pods failed"
}

runner_check() {
  local note=$1 die_pre=$2 die_post=$3 script=$4 out rc=0
  shift 4
  note "$note"
  if [ -n "$SOURCE_DATA" ]; then
    (umask 077 && runner_exec -i sh -c "$script" sh "$@" >>"$RUN_DIR/logs/private.log") || rc=$?
  else
    out=$(runner_exec -i sh -c "$script" sh "$@" 2>&1) || rc=$?
    [ -z "$out" ] || note "$out"
  fi
  ((rc == 0)) || die "$die_pre (exit $rc)$die_post"
}

copy_guard() {
  local what=$1 die_post=$2 db=${3:-dispatch} head=${4:--check-target} script proxy=""
  copy_load_state
  ! state_is '.sql_proxy != null' || proxy="-proxy-address $SQL_PROXY_ADDRESS"
  script=$(copy_script "" "$db" "$head" "$proxy")
  runner_check "$what: checking the copy target guard in the runner (loadgen copy $head, $COPY_TARGET_NOTE, database $db${proxy:+, and that the Auth Proxy beside it reaches the same server})" \
    "$what: the copy target guard refused the database $db" "$die_post" "$script"
}

probe_visibility_set() {
  local what=$1 visibility=$2
  copy_load_state
  runner_check "$what: making PROBEA and PROBEB $visibility on the copy (loadgen copy -probe-visibility $visibility, $COPY_TARGET_NOTE)" \
    "$what: loadgen copy -probe-visibility $visibility did not make PROBEA and PROBEB $visibility" "; its message is $(message_place)" \
    "$(copy_script "" dispatch "-probe-visibility $visibility" "")"
}

# copy_visibility_check WHAT VISIBILITY STOPPED [MODE]: MODE as copy_script takes it.
copy_visibility_check() {
  local what=$1 visibility=$2 stopped=$3 need="a replay without --probe and a copy's freeze need it to hold no private project and no limited member, as production holds none"
  [ "$visibility" = public ] || need="a replay with --probe needs its PROBEA and PROBEB both private"
  copy_load_state
  runner_check "$what: checking the copy's private projects and limited members (loadgen copy -check-visibility $visibility): $need" \
    "$what: loadgen copy -check-visibility $visibility refused the copy: $need" \
    "; its message is $(message_place), and $stopped. cluster.sh probe-visibility --namespace $NS $visibility makes PROBEA and PROBEB $visibility" \
    "$(copy_script "" dispatch "-check-visibility $visibility" "" "${@:4}")"
}

cmd_probe_visibility() {
  parse "namespace run" "" "$@"
  positional 1 "one argument, private or public"
  local visibility=${POS[0]}
  [ "$visibility" = private ] || [ "$visibility" = public ] ||
    die "probe-visibility: '$visibility' is neither private (for a replay with --probe) nor public (for every other)"
  use_run
  put_loadgen
  probe_visibility_set probe-visibility "$visibility"
}

tenfold_visibility() {
  put_loadgen
  if [ -n "$1" ]; then probe_visibility_set tenfold private; else probe_visibility_set tenfold public; fi
}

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

scratch_name() {
  [[ $1 == "$SCRATCH_PREFIX"?* && $1 =~ ^[a-z][-a-z0-9]*$ ]] && ((${#1} <= 78))
}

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

scratch_delete_after() {
  local t
  [[ $1 =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && t=$(date -u -d "$1" +%s 2>/dev/null) &&
    [ "$(date -u -d "@$t" +%Y-%m-%dT%H:%M:%SZ)" = "$1" ] && ((t > $(now) && t <= $(now) + SCRATCH_DELETE_AFTER_MAX_HOURS * 3600))
}

scratch_part() {
  [[ $1 =~ ^[a-z0-9-]+$ ]] && ((${#1} <= SCRATCH_PART_MAX))
}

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

scratch_sql_run() {
  local verb=$1 name="" part="" label args dir job manifest log cond="" code="" deadline requested returned line session="" billing_key="" lost="" why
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
    billing_key=$(run_billing_label_key) || die "$CMD: reading the run's billing label key failed (above)"
  else
    dir=$CLUSTER_ROOT/instances
    (umask 077 && mkdir -p -- "$dir") || die "$CMD: cannot create $dir"
  fi
  SCRATCH_SQL_DIR=$dir log=$dir/scratch-sql-$verb-$label.log
  job=${P}scratch-sql-$(random_hex 4)
  manifest=$(render_manifest "$MANIFESTS/scratch-sql.yaml" "NAMESPACE=$NS" "SCRATCH_SQL_JOB=$job" "SCRATCH_SQL_RUN=${RUN:-$RUN_NAME}" \
    "BILLING_LABEL_KEY=$billing_key" "OMP_SESSION=$session" "RESTORE_SERVICE_ACCOUNT=$RESTORE_SERVICE_ACCOUNT_DEFAULT" "SCRATCH_SQL_IMAGE=$SCRATCH_SQL_IMAGE" \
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
  kube_read logs "job/$job" -c scratch-sql >"$log" 2>&1 || {
    note "$CMD: reading the log of the tool's Job $job failed; $log holds what kubectl said"
    SCRATCH_SQL_RETRY=""
  }
  code=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
    jq -r '[.items[].status.containerStatuses[]? | .state.terminated.exitCode | select(. != null)] | last // empty' 2>/dev/null) || code=""
  kube delete job "$job" --ignore-not-found --wait=false >/dev/null 2>&1 ||
    note "$CMD: deleting the tool's Job $job failed; kubectl -n $NS delete job $job removes it"
  if [ -n "$SCRATCH_SQL_RECORD" ]; then
    # shellcheck disable=SC2016
    jq --arg v "$verb" --argjson a "$args" --arg q "$requested" --arg r "$returned" --arg e "$code" --arg c "${cond:-none}" \
      '. + [{verb: $v, args: $a[1:], requested_at: $q, returned_at: $r, end: $c, exit: (if $e == "" then null else ($e | tonumber) end)}]' \
      "$SCRATCH_SQL_RECORD" >"$SCRATCH_SQL_RECORD.tmp" && mv -- "$SCRATCH_SQL_RECORD.tmp" "$SCRATCH_SQL_RECORD" ||
      die "$CMD: recording the tool's $verb in $SCRATCH_SQL_RECORD failed"
  fi
  [ -z "$part" ] ||
    lost=" It is not retried: an instance it made before it failed is deleted by the deployment's sweeper at its DELETE_AFTER."
  if [ "$cond" != Complete ]; then
    why="the scratch-instance tool's $verb of $label $([ -n "$cond" ] && echo "ended $cond" || echo "did not end within $((SCRATCH_SQL_WAIT_SECONDS + SCRATCH_SQL_MARGIN_SECONDS)) s") (exit ${code:-unknown}); the last lines of $log: $(grep -vE '^[][{},[:space:]]*$' -- "$log" | tail -n 8 | tr -s '[:space:]' ' ')"
    [ -n "$SCRATCH_SQL_RETRY" ] && [ "$cond" = Failed ] || die "$CMD: $why$lost"
    note "$CMD: $why"
    return 1
  fi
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

# scratch_clone SOURCE PART DELETE_AFTER is the tool's clone, asked for up to SCRATCH_CLONE_TRIES
# times: Cloud SQL refuses a clone beside another operation of its source, and it can take one and
# leave the new instance FAILED, which is deleted before the next try. An instance that could not be
# deleted, or a log that could not be read and may name one, ends the tries, so a run never pays for
# two instances at a time.
scratch_clone() {
  local try left
  for ((try = 1; try < SCRATCH_CLONE_TRIES; try++)); do
    SCRATCH_SQL_RETRY=1
    if scratch_sql_run clone "$@"; then
      SCRATCH_SQL_RETRY=""
      return 0
    fi
    left=$(sed -nE "s/^($SCRATCH_PREFIX$2-[a-z0-9]{6}): operation .*/\\1/p" -- "$SCRATCH_SQL_DIR/scratch-sql-clone-$2.log" | tail -n1)
    [ -z "$left" ] || scratch_sql_run delete "$left" ||
      die "$CMD: Cloud SQL left the clone $left FAILED and it could not be deleted, so no other clone is asked for beside it: the instance $left stands until $3, when the deployment's sweeper deletes it; delete it sooner with a Job (cluster.sh run-job) of: $(scratch_delete_command "$left")"
    SCRATCH_SQL_RETRY=""
    note "$CMD: Cloud SQL made no clone of $1 for $2 at try $try of $SCRATCH_CLONE_TRIES; the next is in $SCRATCH_CLONE_PAUSE_SECONDS s"
    sleep "$SCRATCH_CLONE_PAUSE_SECONDS"
  done
  scratch_sql_run clone "$@"
}

scratch_delete_command() {
  printf 'cluster.sh instance --namespace %s --instance-prefix %s --tool-configmap %s --tool-key %s%s delete %s' "$NS" "$SCRATCH_PREFIX" \
    "$SCRATCH_TOOL_CONFIGMAP" "$SCRATCH_TOOL_KEY" "$([ "$SCRATCH_SQL_IMAGE" = "$SCRATCH_SQL_IMAGE_DEFAULT" ] || printf ' --scratch-sql-image %s' "$SCRATCH_SQL_IMAGE")" "$1"
}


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

restore_pod_wait() {
  local deadline=$(($(now) + POD_WAIT_SECONDS)) pod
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
      note "the restore Job ran no pod within $POD_WAIT_SECONDS s (kubectl -n $NS describe job restore says why: a ServiceAccount $1 that is not in $NS, or one that may not read the bucket, leaves its pod pending)"
      return 1
    }
    sleep 3
  done
}

# The restoring login is the server's role, whose sessions the server's migration ends at 30 s.
# shellcheck disable=SC2016
RESTORE_PSQL='pq() { PGOPTIONS="-c statement_timeout=0" PGHOST=$DSN_HOST PGPORT=$DSN_PORT PGUSER=$DSN_USER PGPASSWORD=$DSN_PASSWORD PGSSLMODE=$DSN_SSLMODE psql -X -v ON_ERROR_STOP=1 -At "$@"; }'

restore_cloudsql_script() {
  copy_load_state
  # shellcheck disable=SC2016
  printf '%s\n' 'set -e' "$RESTORE_PSQL" \
    'echo "restore step: the target guard on database postgres"' "$(copy_script "" postgres "-check-target -restore-create" "")" \
    'echo "restore step: create database dispatch"' "pq -d postgres -c 'create database dispatch'" 'rm -f "$f"' \
    'echo "restore step: the target guard on database dispatch"' "$(copy_script "" dispatch -check-target "")" \
    'echo "restore step: loadgen restore"' "$1" \
    'echo "restore step: create extension pg_stat_statements"' "pq -d dispatch -c 'create extension if not exists pg_stat_statements'"
}

# shellcheck disable=SC2016
RESTORE_DUMP_LOAD='/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -jobs "$3"'
# shellcheck disable=SC2016
RESTORE_SEALED_LOAD='SSL_CERT_FILE=/work/ca-certificates.crt /work/loadgen restore -dump-bucket "$1" -dump-prefix "$2" -dump-key-secret "$4" -dump-manifest-sha256 "$5" -dsn-file "$f" -jobs "$3"'
# shellcheck disable=SC2016
RESTORE_SEED_LOAD='/work/loadgen restore -seed-manifest "$1" -seed-issue "$2" -seed-dir /work/seed -seed-wait "$4" -dsn-file "$f" -jobs "$3"'

RESTORE_WORK=1Gi RESTORE_EPHEMERAL=2Gi

RESTORE_READ_SCRIPT=$RESTORE_PSQL$'\n'"pq -d dispatch -c 'select record::text from loadtest_restore.source' && pq -d dispatch -c \"select pg_database_size('dispatch')\""

restore_run() {
  local bucket=$1 prefix=$2 sa=$3 jobs=$4 dump_claim=${5:-} from values=() text job pod log rc=0 record size gib need claim volume cloudsql=false accept
  local load=$RESTORE_DUMP_LOAD args=("$RESTORE_DUMP_MOUNT" "$prefix" "$jobs") source=("DUMP_BUCKET=$bucket" "DUMP_PREFIX=${prefix%/}") reads="at $RESTORE_DUMP_MOUNT"
  from=${dump_claim:+the claim $dump_claim} from=${from:-gs://$bucket/$prefix}
  log=$RUN_DIR/logs/restore.log accept=$(accept_private_flags)$(accept_dump_flags)
  [ -z "$dump_claim" ] || source=("DUMP_CLAIM=$dump_claim" "DUMP_PREFIX=${prefix%/}")
  if [ -n "$DUMP_KEY_SECRET" ]; then
    load=$RESTORE_SEALED_LOAD args=("$bucket" "$prefix" "$jobs" "$DUMP_KEY_SECRET" "$DUMP_MANIFEST_SHA256")
    source=("GOOGLE_API_ADDRESS=$GOOGLE_API_ADDRESS") reads="read with the key $DUMP_KEY_SECRET, and no bucket mounted"
  fi
  [ "$(state '.database // "incluster"')" != cloudsql ] || cloudsql=true
  text=$(manifest_values) || die "restore: reading state.json's values for manifests/restore.yaml failed, so nothing was changed"
  mapfile -t values <<<"$text"
  job=$(render_manifest "$MANIFESTS/restore.yaml" "${values[@]}" "RESTORE_SERVICE_ACCOUNT=$sa" "RESTORE_DEADLINE=$(job_pod_deadline "$RESTORE_SECONDS")" \
    "RESTORE_WORK=$RESTORE_WORK" "RESTORE_EPHEMERAL=$RESTORE_EPHEMERAL" "${source[@]}") ||
    die "restore: rendering manifests/restore.yaml failed, so nothing was changed"
  if ! "$cloudsql"; then
    note "restore: stopping Dispatch and both listeners, and making database dispatch empty"
    stop_copy
  fi
  SOURCE_DATA=1
  # shellcheck disable=SC2016 # $t, $b, $c, $a and $r are jq's variables
  state_set '.restore = {started_at: $t} + (if $c != "" then {claim: $c} else {bucket: $b} end) + (if $a == "" then {} else {accept: {snapshot: $a, reason: $r}} end)
      | del(.image_migrations, .made_up_template)' \
    --arg t "$(utc_now)" --arg b "$bucket" --arg c "$dump_claim" --arg a "${OPT[accept-dump]:-}" --arg r "${OPT[accept-dump-reason]:-}"
  if ! "$cloudsql"; then
    psql_write postgres 'drop database if exists dispatch with (force)' >/dev/null ||
      die "restore: dropping database dispatch failed"
    psql_write postgres 'create database dispatch owner dispatch' >/dev/null ||
      die "restore: creating the empty database dispatch failed"
    pg_parameters_unlog
    pg_wal_for_load
  fi

  copy_is_ours "the restore Job" ||
    die "restore: refusing to create the restore Job: the lock does not give this run the copy (above)"
  kube create -f - <<<"$job" >/dev/null ||
    die "restore: kubectl create of the restore Job (manifests/restore.yaml) failed; if a killed restore left one behind, remove it with: kubectl -n $NS delete job -l $RUN_LABEL=$RUN,$ROLE_LABEL=restore"
  pod=$(restore_pod_wait "$sa") || {
    restore_delete
    die "restore: the restore Job's pod did not run (above)"
  }
  note "restore: the restore Job runs pod $pod as $sa, with $from $reads"
  if ! copy_is_ours "the restore's pod $pod" || ! kube cp "$LOADGEN" "$pod:/work/loadgen" -c restore >/dev/null || ! accept_private_restore_put "$pod"; then
    restore_delete
    die "restore: copying loadgen${accept:+ and the file of --accept-private-projects} into the restore's pod $pod failed"
  fi
  if [ -n "$DUMP_KEY_SECRET" ] && ! kube cp "$(cp_source "$RESTORE_CA_FILE")" "$pod:/work/ca-certificates.crt" -c restore >/dev/null; then
    restore_delete
    die "restore: copying the root certificates $RESTORE_CA_FILE into the restore's pod $pod failed"
  fi

  if "$cloudsql"; then
    note "restore: in the restore's pod, the target guard on database postgres of instance $(state .cloudsql.instance) (loadgen copy -check-target -restore-create), create database dispatch, the guard on dispatch, loadgen restore of $from (-jobs $jobs) and pg_stat_statements; log $log"
    restore_cloudsql_load "$pod" "$load$accept" "${args[@]}"
    record=$RESTORE_RECORD size=$RESTORE_SIZE
  else
    note "restore: loadgen restore of $from into database dispatch (-jobs $jobs); log $log"
    # shellcheck disable=SC2016 # expanded by the restore pod's sh
    SOURCE_DATA="" copy_exec "$pod" restore "the restore's pod $pod" -t "$RESTORE_SECONDS" -i sh -c '
f=$(umask 077; mktemp /work/dsn.XXXXXX) || exit 1
trap '\''rm -f "$f"'\'' EXIT
cat >"$f" || exit 1
'"$load$accept" sh "${args[@]}" >"$log" 2>&1 \
      <<<"host=${P}postgres.$NS.svc port=5432 user=dispatch password='$(state .secrets.pg_password)' dbname=dispatch sslmode=disable" ||
      rc=$?
    restore_delete
    ((rc == 0)) || die "restore: loadgen restore ended with $rc ($(failure_facts "$log")); its private log is $log"

    psql_write dispatch 'create extension if not exists pg_stat_statements' >/dev/null ||
      die "restore: create extension pg_stat_statements in the restored database failed"
    record=$(psql_at dispatch 'select record::text from loadtest_restore.source') ||
      die "restore: reading the source the restore recorded (loadtest_restore.source) failed"
    size=$(psql_at dispatch "select pg_database_size('dispatch')") || die "restore: reading database dispatch's size failed"
  fi
  [[ $size =~ ^[0-9]+$ ]] || die "restore: database dispatch's size reads '$size', not a number of bytes"
  gib=$(awk -v b="$size" 'BEGIN { printf "%.1f", b / 1073741824 }')
  # shellcheck disable=SC2016 # $r, $p, $t and $z are jq variables
  state_set '.restore = (.restore | {bucket, claim, accept} | with_entries(select(.value != null))) + {dump_prefix: $p, snapshot: ($r | fromjson | .snapshot_time),
      build_started_at: ($r | fromjson | .build_started_at), restored_at: $t, size_bytes: ($z | tonumber)}' \
    --arg r "$record" --arg p "$prefix" --arg t "$(utc_now)" --arg z "$size"
  note "restore done: the dump's snapshot $(state .restore.snapshot), the restore's start $(state .restore.build_started_at); database dispatch is $gib GiB"

  claim=$(state '.postgres.claim_multiple // empty')
  [ -n "$claim" ] || return 0
  need=$(awk -v b="$size" -v m="$claim" -v f="$PG_CLAIM_FILL" 'BEGIN { v = b / 1073741824 * m / f; c = int(v); if (c < v) c++; print c }')
  volume=$(state .postgres.volume)
  ((need <= ${volume%Gi})) ||
    die "restore: the restored database at multiple $claim with 30% free needs a ${need}Gi claim, more than this run's $volume; bring the copy up again with --source-size-gib $gib --claim-multiple $claim"
}

restore_cloudsql_load() {
  local pod=$1 load=$2 log=$RUN_DIR/logs/restore.log rc=0 out step
  shift 2
  SOURCE_DATA="" copy_exec "$pod" restore "the restore's pod $pod" -t "$RESTORE_SECONDS" sh -c "$(restore_cloudsql_script "$load")" sh "$@" </dev/null >"$log" 2>&1 || rc=$?
  if ((rc == 0)); then
    out=$(source_private "reading the restored database in the restore's pod $pod" kube_read exec "$pod" -c restore -- sh -c "$RESTORE_READ_SCRIPT" </dev/null) || {
      restore_delete
      die "restore: reading the source the restore recorded (loadtest_restore.source) and database dispatch's size in the restore's pod failed"
    }
    RESTORE_RECORD=$(sed -n 1p <<<"$out") RESTORE_SIZE=$(sed -n 2p <<<"$out")
  fi
  restore_delete
  if ((rc != 0)); then
    step=$(sed -n 's/^restore step: //p' -- "$log" | tail -n1)
    die "restore: the restore into instance $(state .cloudsql.instance) stopped at its step '${step:-before any step}' (exit $rc), so nothing after it ran: $(log_said 3 "$log")"
  fi
}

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
  # shellcheck disable=SC2016
  state_set '.restore = {started_at: $t} | del(.made_up_template)' --arg t "$(utc_now)"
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
  # shellcheck disable=SC2016
  state_set '.restore = ($r | fromjson | {kind, seed_manifest, seed_dump_sha256, seed_issue, snapshot: .snapshot_time, build_started_at,
      restored_at: $t, size_bytes: ($z | tonumber)})' --arg r "$RESTORE_RECORD" --arg t "$(utc_now)" --arg z "$RESTORE_SIZE"
  note "restore done: the seed $(state .restore.seed_dump_sha256) of $name, its snapshot (the end of its replay window) $(state .restore.snapshot), the restore's start $(state .restore.build_started_at); database dispatch is $(awk -v b="$RESTORE_SIZE" 'BEGIN { printf "%.1f", b / 1073741824 }') GiB"
}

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

sql_pod_psql() {
  local seconds=$1
  shift
  # shellcheck disable=SC2016
  copy_exec "$RESTORE_POD" restore "the SQL pod $RESTORE_POD" -t "$seconds" sh -c "$RESTORE_PSQL"$'\n''db=$1; shift; pq -d "$db" "$@"' sh "$@" </dev/null
}

COPY_DIR=/work/copy
STAGE_LOG_DIR=/work/stage-logs

COPY_RANK_DB=dispatch_rank

COPY_SEED_FINISH_STARTED="" COPY_SEED_FINISH_ENDED="" COPY_STEPS='[]' COPY_DISPATCH_STARTED=""

COPY_MAX_MULTIPLE=""

COPY_DEFER_READY=""

# shellcheck disable=SC2016 # expanded by the runner's sh
read -r -d '' COPY_DSN_ENV_PREFIX <<'PREFIX' || true
enc() { printf %s "$1" | od -An -tx1 -v | tr -d ' \n' | sed 's/../%&/g'; }
f=$(umask 077; mktemp /work/dsn.XXXXXX) || exit 1
trap 'rm -f "$f"' EXIT
trap : TERM
printf %s "postgres://$(enc "$DSN_USER"):$(enc "$DSN_PASSWORD")@$DSN_HOST:$DSN_PORT/${DSN_DBNAME:-dispatch}?sslmode=$DSN_SSLMODE" >"$f"
PREFIX
COPY_DSN_ENV_PREFIX=${COPY_DSN_ENV_PREFIX%$'\n'}

copy_load_state() {
  local values st
  values=$(jq -r '(.database // "incluster"), .cloudsql.prod_address, .cloudsql.instance_prefix, .cloudsql.instance' "$STATE") || values=""
  mapfile -t st <<<"$values"
  if [ "${st[0]}" = cloudsql ]; then
    CS_PROD_ADDRESS=${st[1]:-} CS_INSTANCE_PREFIX=${st[2]:-}
    # shellcheck disable=SC2016 # $f and $DSN_INSTANCE are the runner's sh variables
    COPY_TARGET='-target cloudsql -dsn-file "$f" -instance "$DSN_INSTANCE" -prod-address '"$CS_PROD_ADDRESS"' -instance-prefix '"$CS_INSTANCE_PREFIX"
    COPY_TARGET_NOTE="-target cloudsql, instance ${st[3]:-}, prod-address $CS_PROD_ADDRESS, instance-prefix $CS_INSTANCE_PREFIX"
  else
    local service_run lock lock_run v
    service_run=$(kube get service "${P}postgres" -o 'jsonpath={.metadata.labels.dispatch-loadtest/run}') ||
      die "copy: kubectl could not read the run label of Service ${P}postgres in $NS"
    lock=$(kube_lock_get)
    lock_run=$(jq -r '.data.run // ""' <<<"$lock")
    for v in "$service_run" "$lock_run"; do
      [[ $v =~ ^[a-z0-9][a-z0-9-]*$ ]] ||
        die "copy: Service ${P}postgres's run label ('$service_run') and the lock $LOCK's run id ('$lock_run') in $NS must each be a run id"
    done
    # shellcheck disable=SC2016 # $f is the runner's sh variable
    COPY_TARGET='-target incluster -dsn-file "$f" -namespace '"$NS${P:+ -pg-service ${P}postgres}"' -service-run '"$service_run"' -lock-run '"$lock_run"
    COPY_TARGET_NOTE="-target incluster, the copy's Postgres pod, Service run label $service_run, lock run $lock_run"
  fi
}

copy_image_migrated() {
  jq -e --arg db "$1" '.image_migrations[$db] as $m
    | $m != null and $m.image == .images.dispatch and $m.host == (.cloudsql.host // "incluster")
      and $m.port == (.cloudsql.port // "5432") and ($m.job.completed_at | type == "string" and length > 0)' "$STATE" >/dev/null
}

copy_mark_serving() {
  local db=${1:-dispatch} at=${2:-} script
  if ! copy_image_migrated "$db" && ! state_is '.copy_image_migrated // false'; then return; fi
  copy_load_state
  script=$(printf '%s\nDSN_DBNAME=%s\n%s\n/work/loadgen copy-fills -mark-serving %s -image-migrated -after-copy-fill search_items\n' \
    "$at" "$db" "$COPY_DSN_ENV_PREFIX" "$COPY_TARGET")
  runner_check "checking database $db before a Dispatch server starts" \
    "copy-fills refused database $db" ", so no Dispatch server was started" "$script" </dev/null
}

copy_server_change() {
  local db=$1 at=$2 replicas=$3
  shift 3
  if ((replicas > 0)); then copy_mark_serving "$db" "$at"; fi
  "$@"
}

copy_image_migration_require() {
  if state_is '.restore.dump_prefix != null' && ! copy_image_migrated "$1"; then
    die "$CMD: dump database $1 has no recorded successful migrate step of $(state .images.dispatch) on this database; no copy write ran"
  fi
}

copy_mode_flags() {
  if copy_image_migrated "$1"; then
    printf '%s' ' -image-migrated -after-copy-fill search_items'
  fi
}

# copy_script MARKER DB HEAD TAIL [MODE]: a check of a finished copy gives an empty MODE, since -image-migrated takes
# only the migrations of the builds that a dump may come from, and a later build may have rolled over the copy.
copy_script() {
  local marker=$1 db=$2 head=$3 tail=$4 mark="" headp="" mode
  mode=${5-$(copy_mode_flags "$db")}
  [ -z "$marker" ] || mark="# $marker"$'\n'
  [ -z "$head" ] || headp="$head "
  printf '%sDSN_DBNAME=%s\n%s\n/work/loadgen copy %s%s%s %s\n' "$mark" "$db" "$COPY_DSN_ENV_PREFIX" "$headp" "$COPY_TARGET" "$mode" "$tail"
}

copy_fill_counts_check() {
  local record differences
  record=$(runner_exec cat "$COPY_DIR/copy-fills.json") ||
    die "copy: the explicit search_items fill wrote no readable copy-fills.json; no server was started"
  differences=$(jq -r --arg id "$RUN" '
    def count: type == "number" and . >= 0 and floor == .;
    ["ask","comment","document","issue","message"] as $kinds
    | [if .copy_id != $id then "copy_id does not match " + $id else empty end,
       if .fill != "search_items" then "fill is not search_items" else empty end,
       ($kinds[] as $kind
        | if (.expected[$kind] | count) and (.actual[$kind] | count) and .expected[$kind] == .actual[$kind]
          then empty else "\($kind): expected \(.expected[$kind] // "missing"), actual \(.actual[$kind] // "missing")" end),
       if ((.expected | keys | sort) != $kinds) or ((.actual | keys | sort) != $kinds)
          then "the record must contain exactly the five search kinds" else empty end]
    | join("; ")' <<<"$record") ||
    die "copy: copy-fills.json is not a valid five-kind fill record; no server was started"
  [ -z "$differences" ] ||
    die "copy: copy-fills.json does not prove matching counts for copy $RUN: $differences; no server was started"
  printf '%s\n' "$record" >"$RUN_DIR/copy-fills.json" ||
    die "copy: writing the explicit search_items fill counts failed"
  note "copy: the explicit search_items fill counts match for all five kinds: $(jq -c .actual <<<"$record")"
}

runner_runs() {
  local said
  # shellcheck disable=SC2016 # expanded by the runner's sh
  said=$(kube_read exec "$RUNNER_POD" -c runner -- sh -c 'f=/work/logs/$1; [ ! -e "$f.rc" ] && read -r pid <"$f.pid" && kill -0 "$pid" && echo runs' sh "$1" 2>/dev/null) || said=""
  [ "$said" = runs ]
}

COPY_RESUME=false

copy_detached() {
  local name=$1 timeout=$2 desc=$3 script=$4 then=${5:-} rc
  if "$COPY_RESUME" && runner_runs "$name"; then
    note "copy --resume: $desc still runs in the runner, so this waits for it and starts no second one"
  else
    runner_start "$name" setsid sh -c "$script" sh
  fi
  rc=$(runner_wait "$name" "$timeout")
  [ "$rc" = 0 ] || die "copy: $desc ended with $rc; see $RUN_DIR/logs/$name.log${then:+; $then}"
}

# The immutable replay seed holds this many documents whose stored state no server since renders to
# their latest version's text, so each stays owed a block index for good.
SEED_UNINDEXED_DOCUMENTS=4

seed_finish_script() {
  local unindexed work=" -skip-tree-fill"
  unindexed=$(state '.unindexed_documents // empty')
  [ -z "$SEED_MANIFEST" ] && [ "$SHAPE_COPY_SOURCE_KIND" != seed ] || unindexed=$SEED_UNINDEXED_DOCUMENTS
  unindexed=${unindexed:+ -unindexed-documents $unindexed}
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  if copy_image_migrated dispatch || state_is '.copy_image_migrated // false'; then work=" -image-migrated"; fi
  printf '# %s\n%s\n/work/loadgen seed-finish -pg-file "$f"%s%s -timeout %s\n' "$1" "$COPY_DSN_ENV_PREFIX" "$unindexed" "$work" "$SEED_FINISH_TIMEOUT"
}

seed_unindexed_fits() {
  [ "${OPT[unindexed-documents]:-$1}" = "$1" ] ||
    die "$CMD: --unindexed-documents ${OPT[unindexed-documents]} beside the seed of $2, whose own number is $1: give that number or leave the option out"
}

reuse_unindexed_fits() {
  local number
  # shellcheck disable=SC2016 # $n is jq's variable
  number=$(jq -r --arg n "$SEED_UNINDEXED_DOCUMENTS" '.source | objects | select(.kind == "seed") | .unindexed_documents // $n' "$1") ||
    die "$CMD: '$1' is not a copy.json"
  [ -z "$number" ] || seed_unindexed_fits "$number" "'$1'"
}

# A prepare bounds each wait of its seed-finishes by --graph-build-timeout; a plain copy has no such flag.
seed_finish_bound() {
  [ -z "$PREPARE_GRAPH_BUILD_TIMEOUT" ] ||
    echo "--graph-build-timeout $PREPARE_GRAPH_BUILD_TIMEOUT bounds each of its waits, the search upkeep's first count among them, so give a longer one if the log says that a wait reached it"
}

copy_seed_finish() {
  COPY_SEED_FINISH_STARTED=$(utc_ms)
  copy_once copy-seed-finish "$COPY_SEED_FINISH_SECONDS" "loadgen seed-finish" "$(seed_finish_script copy-seed-finish)" "$(seed_finish_bound)"
  COPY_SEED_FINISH_ENDED=$(utc_ms)
}

copy_once() {
  local name=$1 ended
  COPY_SKIPPED=""
  ended=$(state ".copy_stages[\"$name\"] // empty")
  if [ -n "$ended" ]; then
    note "copy --resume: $name ended at $ended, so it is not run again"
    COPY_SKIPPED=1
    return 0
  fi
  copy_detached "$@"
  # shellcheck disable=SC2016 # $n and $t are jq's variables
  state_set '.copy_stages[$n] = $t' --arg n "$name" --arg t "$(utc_now)"
}

copy_rank_clone_done() {
  # shellcheck disable=SC2016 # expanded by the runner's sh
  kube_read exec "$RUNNER_POD" -c runner -- sh -c 'test -e "$1"' sh "$COPY_DIR/rank-clone.done" >/dev/null 2>&1
}

RANK_VALUES=(DISPATCH_NAME="${P}dispatch-rank" DISPATCH_SERVICE="${P}dispatch-rank" DISPATCH_ROLE=dispatch-rank
  "DSN_DBNAME=$COPY_RANK_DB" DATABASE_URL_KEY=RANK_DATABASE_URL DISPATCH_ROLES=api,rooms)

apply_dispatch_rank() {
  local values=() text manifest
  text=$(manifest_values) || die "copy: reading state.json's values for dispatch-rank failed"
  mapfile -t values <<<"$text"
  manifest=$(render_manifest "$MANIFESTS/dispatch.yaml" "${RANK_VALUES[@]}" "${values[@]}") ||
    die "copy: rendering dispatch-rank (the ranking Dispatch) from manifests/dispatch.yaml failed (above), so it was not applied"
  copy_server_change "$COPY_RANK_DB" "" 0 kube "${SSA[@]}" <<<"$manifest" >/dev/null ||
    die "copy: applying dispatch-rank (the ranking Dispatch) failed"
  dispatch_env_set "${P}dispatch-rank"
}

dispatch_roles_check() {
  local lacks
  lacks=$(settings_lacking DISPATCH_ROLES) || die "copy: reading the run's settings table from state.json failed"
  [ -z "$lacks" ] ||
    die "copy: the image $(state .images.dispatch) lists no DISPATCH_ROLES in its settings table (envoy-dispatch settings, read by its probe), so dispatch-rank would run every role's jobs on the source's data before the scrub; stopped before the ranking copy"
}

# shellcheck disable=SC2016 # $run, $db and the rest are jq's variables
DISPATCH_RANK_JQ='def host: sub(".*@"; "") | sub(":[0-9]+$"; "");
  def setting($env; $name): [$env[] | select(.name == $name) | .value // "a reference"] | join(" and ");
  .spec.template.spec as $pod
  | ([$pod.containers[] | select(.name == "envoy-dispatch")][0]) as $server
  | $server.env as $env
  | "\($run.namespace).svc" as $svc
  | [$pod.hostAliases[]? | select(.ip | IN($run.sign_in_ip, $run.embed_ip, $run.file_store_ip))] as $aliases
  | [(if $server.image != $run.image then "its image is \($server.image), not the run\u0027s \($run.image)" else empty end),
    (if $server.command[:4] == ["/opt/loadgen/loadgen", "server-log", "-dir", "/var/run/server-log"] then empty
     else "its output goes to its container\u0027s log" end),
    (setting($env; "DISPATCH_ROLES") | if . != "api,rooms" then "DISPATCH_ROLES is \(if . == "" then "unset" else . end), not api,rooms" else empty end),
    (if $run.database == null then
       [$env[] | select(.name == "DATABASE_URL") | .valueFrom.secretKeyRef | "\(.name)/\(.key)"] | join(" and ")
       | if . != $run.secrets[0] + "/RANK_DATABASE_URL" then "DATABASE_URL is \(.), not \($run.secrets[0])/RANK_DATABASE_URL" else empty end
     elif {host: setting($env; "DSN_HOST"), port: setting($env; "DSN_PORT")} != $run.database
       or ([$server.args[]? | select(contains(" dbname=\($db) "))] | length) != 1 then "its database is not \($db) on the run\u0027s server"
     else empty end),
    ($env[] | .name as $name | .value // "" | match("([a-z][a-z0-9+.-]*)://([^/?#, ]+)"; "gi") | select(.captures[0].string != "gs")
       | .captures[1].string | host | . as $host
       | select(startswith($run.prefix) and (endswith("." + $svc) or endswith(".\($svc).cluster.local")) or any($aliases[].hostnames[]; . == $host) | not)
       | "\($name) names the host \($host), which is outside the run"),
    ($pod.hostAliases[]? | select(.ip | IN($run.sign_in_ip, $run.embed_ip, $run.file_store_ip) | not)
       | "its host alias of \(.hostnames | join(" and ")) leads to \(.ip), which is no stand-in of the run"),
    (if any($aliases[]; .ip == $run.sign_in_ip and any(.hostnames[]; . == "accounts.google.com")) then empty
     else "accounts.google.com has no host alias to the run\u0027s stub-identity" end),
    (if setting($env; "GOOGLE_CLOUD_UNIVERSE_DOMAIN") != "\($svc).cluster.local"
     then "GOOGLE_CLOUD_UNIVERSE_DOMAIN is not \($svc).cluster.local, so its file store is outside the run" else empty end),
    (if setting($env; "DISPATCH_APP_CLIENT_ID") != "" and setting($env; "DISPATCH_GITHUB_API_BASE") == ""
     then "DISPATCH_GITHUB_API_BASE is unset beside its GitHub App" else empty end),
    ($pod | .. | objects | .secretKeyRef, .secretRef, .secret | objects | .name // .secretName | . as $secret
       | select(any($run.secrets[]; . == $secret) | not) | "it reads the Secret \($secret), which is not one of the run\u0027s"),
    (if $pod.automountServiceAccountToken != false or any(($pod | .. | objects); has("serviceAccountToken"))
     then "it holds a Kubernetes service account token" else empty end)]
  | if length == 0 then "contained" else unique | join("; ") end'

dispatch_rank_check() {
  local run deployment said
  run=$(state '{namespace, prefix: "'"$P"'", image: .images.dispatch, sign_in_ip: .sign_in_issuer_ip, embed_ip: .stub_embed_ip, file_store_ip,
    database: (if .database == "cloudsql" then {host: .cloudsql.host, port: "\(.cloudsql.port)"} else null end),
    secrets: ((["dispatch-credentials", "listener-credentials", "stub-file-store-account", "stub-legion-tokens"] | map("'"$P"'" + .))
      + (if .database == "cloudsql" then [.cloudsql.login_secret] else [] end))}') ||
    die "copy: reading what dispatch-rank may reach from state.json failed, so it was not started"
  deployment=$(kube_read get deployment "${P}dispatch-rank" -o json) || die "copy: reading the applied dispatch-rank failed, so it was not started"
  said=$(jq -r --argjson run "$run" --arg db "$COPY_RANK_DB" "$DISPATCH_RANK_JQ" <<<"$deployment") ||
    die "copy: checking the applied dispatch-rank failed (above), so it was not started"
  [ "$said" = contained ] ||
    die "copy: dispatch-rank was not started on the source's data before the scrub: ${said:-kubectl gave no Deployment}"
}

delete_dispatch_rank() {
  copy_is_ours "the ranking Dispatch ${P}dispatch-rank" ||
    die "copy: refusing to delete ${P}dispatch-rank in $NS: the lock does not give this run that Deployment (above)"
  kube delete "deployment/${P}dispatch-rank" "service/${P}dispatch-rank" "service/${P}dispatch-rank-pprof" --ignore-not-found --cascade=foreground >/dev/null ||
    die "copy: deleting ${P}dispatch-rank (its Deployment and Services) failed"
}

RANK_DISPATCH_UP=""

dispatch_rank_cancel() {
  [ -n "$RANK_DISPATCH_UP" ] || return 0
  RANK_DISPATCH_UP=""
  kube_read exec "deployment/${P}dispatch-rank" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" >"$RUN_DIR/logs/dispatch-rank.log" ||
    note "copy: dispatch-rank's private log could not be read (above), and it ends with its pod"
  isolated delete_dispatch_rank
  ((ISOLATED_RC == 0)) ||
    note "copy: whether dispatch-rank is gone is not known (above); cluster.sh down --namespace $NS --run $RUN removes it with the run"
}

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

copy_step() {
  # shellcheck disable=SC2016
  COPY_STEPS=$(jq -c --arg n "$1" --arg a "$2" --arg b "$(utc_ms)" '. + [{step: $n, started_at: $a, ended_at: $b}]' <<<"$COPY_STEPS") ||
    die "copy: recording the times of the step $1 failed"
}

copy_run() {
  local private=$3 resume=$4 snapshot=$5 build_start=$6 replay_seconds=${9:-0} rc=0 script tail write_targets="" source_flags="" pg_since finished started delete_words
  local end_at end_by multiply_limit=86400 migrate reserve parts from_dump=$SOURCE_DATA SOURCE_DATA=1
  COPY_MULTIPLE=$1 COPY_BASELINES=$2 COPY_RESUME=$resume
  pg_parameters_unlog
  pg_since=$(utc_now)
  pg_log_start "$RUN_DIR/stage-logs/postgres-copy.log"
  [ -z "${7:-}" ] || write_targets=" -write-targets-from $7 -write-targets-to $8"
  [ -z "$snapshot" ] || source_flags+=" -recovery-point $snapshot"
  [ -z "$build_start" ] || source_flags+=" -build-start $build_start"
  source_flags+=$(state '.restore.accept // empty | " -accept-dump \(.snapshot) -accept-dump-reason \(.reason | @sh)"') || die "copy: reading state.json's accepted dump failed"
  copy_load_state
  ensure_daemons
  put_loadgen
  # shellcheck disable=SC2016 # $s, $b and $m are jq variables
  state_set '.copy = {snapshot: (if $s == "" then null else $s end), build_start: (if $b == "" then null else $b end), multiple: ($m | tonumber)}
      | .copy_stages = (if $r then .copy_stages // {} else {} end)' \
    --arg s "$snapshot" --arg b "$build_start" --arg m "$COPY_MULTIPLE" --argjson r "$resume"

  copy_guard copy ", so no Dispatch was scaled above 0; its message is in the private log named above"
  scrub_record "$RUN"
  copy_image_migration_require dispatch
  finished=$(state '.copy_stages["copy-multiply"] // empty') || die "copy: reading from state.json whether the multiply has ended failed"
  [ -z "$finished" ] || SOURCE_DATA=$from_dump reuse_check_complete "$RUN" "copy --resume"
  dispatch_stop
  listener_start
  delete_words=$(copy_delete_words) || exit 1

  if "$resume" && copy_rank_clone_done; then
    note "copy --resume: the source's ranking is already in the step directory ($COPY_DIR), so step 2 only removes what the ranking used"
  else
    ! "$resume" || delete_dispatch_rank
    dispatch_roles_check
    started=$(utc_ms)
    note "copy: making the ranking copy $COPY_RANK_DB of the source (loadgen copy -make-rank-copy)"
    public_projects_put
    copy_detached copy-rank-make 14400 "loadgen copy -make-rank-copy" "$(copy_script copy-rank-make dispatch -make-rank-copy "$PUBLIC_PROJECTS_FLAG")" "$delete_words"
    copy_guard copy ", so dispatch-rank was not applied; its message is in the private log named above" "$COPY_RANK_DB"
    pg_parameters_unlogged "$COPY_RANK_DB"
    note "copy: ranking the source through dispatch-rank (loadgen copy -rank -rank-side clone)"
    if state_is '.migrate_step // false'; then
      if state_is '.migrate_job != false'; then
        migrate_job_run "${P}dispatch-rank" "${RANK_VALUES[@]:1}" || die "copy: $MIGRATE_ERROR"
      else
        migrate_job_skipped "$COPY_RANK_DB" "the ranking's servers" || die "copy: $MIGRATE_ERROR"
      fi
    fi
    RANK_DISPATCH_UP=1
    apply_dispatch_rank
    dispatch_rank_check
    scale_to "${P}dispatch-rank" 1 "$POD_WAIT_SECONDS" "$DEPLOYMENT_LABEL=${P}dispatch-rank" "$COPY_RANK_DB"
    script=$(copy_script rank-clone "$COPY_RANK_DB" "-rank -rank-side clone" "-server http://${P}dispatch-rank.$NS.svc:8766 -out $COPY_DIR && touch $COPY_DIR/rank-clone.done")
    SOURCE_DATA="" runner_exec -t 7200 sh -c "$script" sh >"$RUN_DIR/logs/copy-rank-clone.log" 2>&1 || rc=$?
    ((rc == 0)) ||
      die "copy: ranking the source failed (exit $rc, $(failure_facts "$RUN_DIR/logs/copy-rank-clone.log")); its private logs are $RUN_DIR/logs/copy-rank-clone.log and, of dispatch-rank, $RUN_DIR/logs/dispatch-rank.log"
    scale_to "${P}dispatch-rank" 0
    RANK_DISPATCH_UP=""
    copy_step ranking "$started"
  fi
  delete_dispatch_rank
  copy_detached copy-rank-drop 3600 "loadgen copy -drop-rank-copy" "$(copy_script copy-rank-drop dispatch -drop-rank-copy "")"

  note "copy: multiplying the copy ($(copy_multiple_flags))"
  public_projects_put
  tail="$(copy_multiple_flags) -private-projects $private -out $COPY_DIR -copy-id $RUN$source_flags$write_targets ${PUBLIC_PROJECTS_FLAG% }"
  tail=${tail% }
  [ -z "${COPY_TITLE_CHECK_ACCEPT:-}" ] || tail+=" -title-check-accept $COPY_TITLE_CHECK_ACCEPT"
  [ -z "${COPY_INDEX_ALLOWANCE:-}" ] || tail+=" -index-allowance $COPY_INDEX_ALLOWANCE"
  if [ -n "$JOB_DEADLINE_SECONDS" ]; then
    [[ $JOB_DEADLINE_SECONDS =~ ^[1-9][0-9]{0,6}$ ]] ||
      die "copy: LOADTEST_JOB_DEADLINE_SECONDS '$JOB_DEADLINE_SECONDS' is not a whole number of seconds: the run-job Job's own deadline"
    migrate=$(state ".migrate_deadline_seconds // $MIGRATE_DEADLINE_SECONDS") || die "copy: reading the run's migrate deadline from state.json failed"
    reserve=$((MIGRATE_WARM_SECONDS + migrate + MIGRATE_WAIT_SLACK_SECONDS + COPY_PROBE_SECONDS + COPY_SEED_FINISH_SECONDS + COPY_RANK_COPY_SECONDS + replay_seconds + COPY_END_ROLL_SECONDS))
    parts="the migrate's $((MIGRATE_WARM_SECONDS + migrate + MIGRATE_WAIT_SLACK_SECONDS)) s (the $MIGRATE_WARM_SECONDS s of the reads before it, its deadline of $migrate s and $MIGRATE_WAIT_SLACK_SECONDS s more), the probe projects' $COPY_PROBE_SECONDS s, seed-finish's $COPY_SEED_FINISH_SECONDS s, the copy's ranking's $COPY_RANK_COPY_SECONDS s, the replay's $replay_seconds s (its lists from the copy, those of a pre-window phase, its window and what --warmup adds to its default) and $COPY_END_ROLL_SECONDS s for the replay's roll and the teardown"
    end_at=$((JOB_STARTED + JOB_DEADLINE_SECONDS - reserve))
    multiply_limit=$((end_at - EPOCHSECONDS))
    ((multiply_limit > 0)) ||
      die "copy: this Job's deadline leaves the multiply no time: it ends at $(hold_at "$((JOB_STARTED + JOB_DEADLINE_SECONDS))"), and the steps after the multiply need $reserve s of it: $parts"
    end_by=$(hold_at "$end_at")
    note "copy: the multiply must end by $end_by, $reserve s before this Job's deadline, which the steps after it need: $parts; it stops before a replica that would end it later, and before an index build that would (loadgen copy -end-by)"
    tail+=" -end-by $end_by"
  fi
  pg_wal_for_load
  started=$(utc_ms)
  copy_once copy-multiply "$multiply_limit" "the multiply (loadgen copy)" "$(copy_script copy-multiply dispatch "" "$tail")" "$delete_words"
  [ -n "$COPY_SKIPPED" ] || copy_step multiply "$started"
  if copy_image_migrated dispatch; then
    started=$(utc_ms)
    script=$(copy_script copy-fills dispatch "" "-copy-id $RUN -out $COPY_DIR")
    script=${script/\/work\/loadgen copy /\/work\/loadgen copy-fills }
    copy_once copy-fills 86400 "the explicit search_items copy fill (loadgen copy-fills)" "$script"
    copy_fill_counts_check
    [ -n "$COPY_SKIPPED" ] || copy_step search-items-rebuild "$started"
  fi
  SOURCE_DATA=$from_dump
  [ -n "$finished" ] || ! "$resume" || reuse_check_complete "$RUN" "copy --resume"
  pg_as_production

  copy_file_search_set
  github_fake_start
  COPY_DISPATCH_STARTED=$(utc_ms)
  dispatch_start
  check_stream_replicas
  note "copy: writing the probe projects through the copy's Dispatch (loadgen copy -probe-projects)"
  script=$(copy_script copy-probe dispatch -probe-projects "-server http://${P}dispatch.$NS.svc:8766 -out $COPY_DIR")
  started=$(utc_ms)
  copy_once copy-probe "$COPY_PROBE_SECONDS" "loadgen copy -probe-projects" "$script"
  [ -n "$COPY_SKIPPED" ] || copy_step probe "$started"
  note "copy: finishing the seed on the copy (loadgen seed-finish)"
  copy_seed_finish
  if copy_image_migrated dispatch || [ -n "$SEED_MANIFEST" ]; then
    sql_pod_up "copy: the copy's readiness"
    if copy_image_migrated dispatch; then
      copy_ready_all "$(duration_seconds "$SEED_FINISH_TIMEOUT")" copy
    else
      copy_ready_meaning "$(duration_seconds "$SEED_FINISH_TIMEOUT")" copy
    fi
    restore_delete
  fi

  note "copy: ranking the copy through the copy's Dispatch (loadgen copy -rank -rank-side copy${COPY_DEFER_READY:+ -defer-ready})"
  script=$(copy_script copy-rank-copy dispatch "-rank -rank-side copy${COPY_DEFER_READY:+ -defer-ready}" "-server http://${P}dispatch.$NS.svc:8766 -out $COPY_DIR")
  copy_once copy-rank-copy "$COPY_RANK_COPY_SECONDS" "loadgen copy -rank -rank-side copy" "$script"
  pg_stage_log copy "$pg_since"
  copy_migrate_stage
  note "copy done: copy.json, copy-steps.json, census-<snapshot>.md and the two rankings are in the runner pod at $COPY_DIR; replay-mix's replay_collect and replay_judge (loadgen job-files) write them to the Job's log (the Job has no Dispatch credential to upload them)"
}

loadgen_mints() {
  local help
  help=$("$1" oidc-mint -h 2>&1 || true)
  [[ $help == *"-sub <subject>=<file>"* ]] ||
    die "up: the loadgen up would run ($1) answers no 'oidc-mint -sub <subject>=<file>', which mints the copy's token issuer once the lock is taken; give a loadgen built from a tree that has loadgen oidc-mint"
}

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
  if ! { valid b64url256 "$(state '.oidc_key.kid // empty')" && valid b64url256 "$(state '.oidc_key.x // empty')" &&
    valid b64url256 "$(state '.oidc_key.y // empty')" && valid jwt "$(state '.secrets.account_token // empty')"; }; then
    die "up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
  fi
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
  principal=$(kube get deployment "${P}dispatch-listener" -o 'jsonpath={.spec.template.spec.containers[0].env[?(@.name=="ENVOY_DISPATCH_PRINCIPAL")].value}') ||
    die "reading dispatch-listener's ENVOY_DISPATCH_PRINCIPAL (kubectl get deployment ${P}dispatch-listener) failed"
  [ -n "$principal" ] ||
    die "dispatch-listener names no ENVOY_DISPATCH_PRINCIPAL (kubectl -n $NS get deployment ${P}dispatch-listener), so it takes a send's source dispatch from no one: it refuses every send Dispatch makes, and Dispatch sends no direct message through its send route (a message to a session no store of the listener knows still goes, as Dispatch publishes it itself). manifests/dispatch-listener.yaml sets it to Dispatch's principal"
  pod=$(find_pod dispatch) && [ -n "$pod" ] || die "found no running Dispatch pod to check Dispatch's identity at dispatch-listener from"
  while :; do
    ran=1
    answer=$(kube exec "$pod" -c envoy-dispatch -- sh -c "$IDENTITY_PROBE_SCRIPT") || ran=0
    status=${answer##*$'\n'} body=${answer%$'\n'*}
    if ((ran == 0)); then
      (($(now) < deadline)) ||
        die "the check of Dispatch's identity at dispatch-listener did not run in $pod within $IDENTITY_CHECK_SECONDS s (kubectl's or curl's words above)"
      note "the check of Dispatch's identity at dispatch-listener did not run in $pod (kubectl's or curl's words above); trying again in 3 s"
    elif [ "$status" != 503 ] || (($(now) >= deadline)); then
      break
    fi
    sleep 3
  done
  if [ "$status" = 400 ] && jq -e '.expected == ["role"] and (.error | contains("-identity-probe"))' <<<"$body" >/dev/null 2>&1; then
    note "dispatch-listener takes a send's role mark from Dispatch's token: $principal, issued by $(state .oidc_issuer)"
  elif [ "$status" = 400 ] && jq -e '.expected == ["target_session"]' <<<"$body" >/dev/null 2>&1; then
    note "dispatch-listener admits Dispatch's token ($principal, issued by $(state .oidc_issuer)); its build reads no send's role mark, so the replay's role-routed sends reach their targets unmarked"
  else
    die "dispatch-listener does not take a send's role mark from Dispatch's token: a send marked with the role -identity-probe, which no claim can name, on the token Dispatch's ENVOY_ACCOUNT_TOKEN_FILE holds was answered $status $body. A 400 naming the role means the mark was taken from $principal, and one naming target_session a listener that admitted the token and reads no mark; a 401 is a token the listener did not verify against $(state .oidc_issuer), a 403 another principal, and a 503 for all of $IDENTITY_CHECK_SECONDS s a listener still starting or one that cannot read its issuer. The replay's role-routed issues need it; kubectl -n $NS exec deployment/${P}dispatch-listener -c envoy-listener -- ${SERVER_LOG_READ[*]} says why"
  fi
}

elapsed_since() { awk -v a="$1" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.1f", b - a }'; }

seed_guard() {
  local db=$1 commit=$2
  if [ -n "$IN_CLUSTER" ]; then
    note "database $db was not checked for the retired fills it still owes: in-cluster mode has no checkout to read $commit's migrations from"
    return 0
  fi
  seed_template_check psql_at "$db" "$(commit_migration_versions "$REPO_DIR" "$commit")"
}

template_guard() {
  local build=""
  seed_guard "$1" "$2"
  [ -n "$IN_CLUSTER" ] || build=$(commit_migration_versions "$REPO_DIR" "$2") || exit 1
  upkeep_counted_check psql_at "$1" "$build"
}

reset_copy() {
  local template=${2:-dispatch_seed}
  if ! db_exists "$template"; then
    [ "$template" = "$REPLAY_TEMPLATE" ] && die "the copy's Postgres has no template database $template; cluster.sh replay-prepare first"
    die "the copy's Postgres has no template database $template; cluster.sh seed first"
  fi
  reset_from_template "$1" "$template"
}

reset_from_template() {
  local record=$1 template=$2 started t0 kv checksum=null trigger lock_inherited
  lock_root "$RUN_DIR"
  lock_inherited=$LOCK_INHERITED
  started=$(utc_now) t0=$EPOCHREALTIME
  template_guard "$template" "$(state .dispatch_commit)"
  stop_copy
  psql_write postgres 'drop database if exists dispatch with (force)' >/dev/null || die "drop database dispatch failed"
  psql_write postgres "create database dispatch template $template" >/dev/null || die "create database dispatch from $template failed"
  # shellcheck disable=SC2016 # $t is jq's variable
  state_set '.made_up_template = $t' --arg t "$template"
  if [ "$template" = "$REPLAY_TEMPLATE" ]; then
    checksum=$(replay_checksum dispatch) || die "loadgen replay-checksum of database dispatch failed"
  fi
  trigger=$(loadgen_local trigger-sql) && [ -n "$trigger" ] || die "loadgen trigger-sql printed no commit trigger for database dispatch"
  psql_write dispatch "$trigger" >/dev/null || die "could not install loadgen trigger-sql's commit trigger on database dispatch"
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
  note "reset done in $(jq -r .seconds "$record") s: database dispatch from $template, NATS purged, both listeners and Dispatch ready, ENVOY_NOTIFICATIONS on 3 replicas"
  if ! "$lock_inherited"; then
    exec 9>&-
    unset LOADTEST_LOCK_TOKEN
  fi
}


runner_exec() { copy_exec "$RUNNER_POD" runner "the runner pod" "$@"; }

cp_source() {
  if [ -L "$1" ]; then readlink -f -- "$1"; else printf '%s\n' "$1"; fi
}

runner_put() {
  local src
  copy_is_ours "the runner pod" || die "refusing to copy $1 into the runner: the lock does not give this run that pod (above)"
  src=$(cp_source "$1") || die "could not resolve the link $1 to copy into the runner"
  kube cp "$src" "$RUNNER_POD:$2" -c runner >/dev/null || die "kubectl cp of $1 into the runner failed"
}

runner_put_private() {
  runner_put "$1" "$2"
  runner_exec chmod 600 "$2" || die "could not make $2 in the runner readable by its owner alone"
}

runner_has() {
  local got
  # shellcheck disable=SC2016 # expanded by the runner's sh
  got=$(kube_read exec "$RUNNER_POD" -c runner -- sh -c 'test "$1" "$2" && sha256sum "$2"' sh "$3" "$2" 2>/dev/null) || return 1
  [ "${got%% *}" = "$(sha256_of "$1")" ]
}

# kubectl cp ends with 0 where its connection drops, as kubectl exec does.
runner_put_whole() {
  local try
  for ((try = 1; try <= 3; try++)); do
    runner_put "$1" "$2"
    ! runner_has "$1" "$2" -f || return 0
    note "the copy of ${1##*/} into the runner is not whole (try $try of 3)"
  done
  die "copying $1 into the runner failed: 3 copies of it came in part"
}

put_executable() {
  if runner_has "$1" "$2" -x; then return 0; fi
  runner_put "$1" "$2"
  runner_exec chmod 755 "$2" || die "chmod of $2 in the runner failed"
}

put_loadgen() { put_executable "$LOADGEN" /work/loadgen; }

runner_start() {
  local input="" stdin=() creds="" on_exit="" dir="" name
  if [ "$1" = -c ] || [ "$1" = -C ] || [ "$1" = -k ] || [ "$1" = -t ] || [ "$1" = -i ] || [ "$1" = -w ] || [ "$1" = -b ] || [ "$1" = -l ] || [ "$1" = -P ]; then
    dir=$2
    [[ $dir =~ ^/work/secrets/[A-Za-z0-9._-]+$ ]] || die "runner_start $1: '$dir' is no directory endpoints gave"
    case $1 in
      -C | -P)
        input=$(replay_api_tokens) || die "reading the copy's API tokens from $STATE failed"
        creds="$REPLAY_RUN_CREDENTIALS; trap - HUP INT TERM; "
        [ "$1" = -C ] || creds="${SQL_PROXY_DSN[*]}; $creds"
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
    stdin=(-i) on_exit=$RUNNER_SECRETS_CLEANUP
  fi
  name=$1
  shift
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec "${stdin[@]}" sh -c 'name=$1; shift; secrets='"'$dir'"'; mkdir -p /work/logs; rm -f "/work/logs/$name.rc" "/work/logs/$name.shell"; '"$creds"'
    ( '"$on_exit"'cd /work || exit 1; "$@" >"/work/logs/$name.log" 2>&1 & child=$!; echo "$child" >"/work/logs/$name.pid"; wait "$child"; echo "$?" >"/work/logs/$name.rc" ) </dev/null >/dev/null 2>&1 & echo "$!" >"/work/logs/$name.shell"' \
    sh "$name" "$@" <<<"$input" || die "$name was not started in the runner pod of $NS"
}

runner_stop() {
  local guard=0
  copy_is_ours "the runner job $1 in the runner pod" || guard=$?
  ((guard == 0)) || return "$guard"
  kube_for 300 exec "$RUNNER_POD" -c runner -- \
    sh -c "pid=\$(cat \"/work/logs/\$1.pid\" 2>/dev/null); kill -${2:-TERM} \"-\$pid\" 2>/dev/null || kill -${2:-TERM} \"\$pid\" 2>/dev/null; exit 0" sh "$1" >/dev/null ||
    return 3
}

# The runner restarts nothing, so a pod that ended (its memory, its node) records no exit status.
runner_ended() { pod_ended "$RUNNER_POD"; }

pod_ended() {
  local said
  said=$(kube get pod "$1" -o 'jsonpath={.status.phase} {.status.containerStatuses[*].state.terminated.reason}' 2>&1) || true
  case $said in
  Failed* | Succeeded* | *NotFound*) printf '%s\n' "${said//$'\n'/ }" ;;
  *) return 1 ;;
  esac
}

# runner_unrecorded NAME: the shell that waits for the runner job NAME ended with no exit status in
# NAME.rc, so none will ever be there. The runner's first process reaps no child, so a shell that
# ended stays a zombie, which kill -0 takes for a live one. The status is looked for last, since the
# shell can write it and end between two reads.
runner_unrecorded() {
  local said
  # shellcheck disable=SC2016 # expanded by the runner's sh
  said=$(kube exec "$RUNNER_POD" -c runner -- sh -c 'f=/work/logs/$1; read -r pid <"$f.shell" || exit 1; stat=""; [ ! -e "/proc/$pid/stat" ] || read -r stat <"/proc/$pid/stat"
    case ${stat##*) } in "" | Z*) [ -s "$f.rc" ] || echo unrecorded ;; esac' sh "$1" 2>/dev/null) || return 1
  [ "$said" = unrecorded ]
}

runner_wait() {
  local name=$1 deadline log_dir=${3:-$RUN_DIR/logs} pid=${4:-} start=${5:-} rc guard NOW
  timer_now "wait $name start"
  deadline=$((NOW + $2))
  local signal=TERM due=$deadline sent=0 ended
  while :; do
    if [ -n "$pid" ] && step_gone "$pid" "$start"; then
      note "job $name: the step that started this wait is gone; the wait ends, stopping no job"
      return 1
    fi
    if rc=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$name.rc" 2>/dev/null) && [[ $rc =~ ^[0-9]+$ ]]; then
      ((sent == 0)) || rc=timeout
      break
    fi
    if ended=$(server_log_stopped); then
      note "job $name: the log of $ended, so the wait ends now and gives no exit status"
      return 1
    fi
    if ended=$(runner_ended); then
      note "job $name: the runner pod $RUNNER_POD has ended ($ended), so the wait ends now and gives no exit status"
      return 1
    fi
    if runner_unrecorded "$name"; then
      note "job $name: the shell that records its exit status in the runner pod $RUNNER_POD is gone and recorded none, so the wait ends now and gives none; the job itself may still run (its pid is in /work/logs/$name.pid, its log in /work/logs/$name.log)"
      return 1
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
  module_files=$(git -C "$REPO_DIR" ls-tree --name-only "$commit" -- go.mod go.sum) || return 1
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
  kube_for "$seconds" exec "${P}postgres-0" -c postgres -- psql -X -q -U dispatch -d "$db" -v ON_ERROR_STOP=1 "${args[@]}" \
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
  jq -nc --arg a "$id" --argjson f "$files" --rawfile e <(printf '%s\n' "${errors[@]}") --slurpfile v <(printf '%s\n' "${written[@]}") \
    '($e | split("\n") | map(select(. != ""))) as $e | {artifact: $a, files: $f, versions: $v} + (if $e == [] then {} else {error: $e} end)'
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
  printf '%s\n' "$(pg_url)" | kube_for $((seconds + 60)) exec -i "$RUNNER_POD" -c runner -- \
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
  jq --slurpfile evidence <(printf '%s' "$evidence") 'if ($evidence | length) == 1 then . + {evidence: $evidence[0]} else error("the stored-order evidence is lost") end' \
    "$dir/stored-order.json" >"$dir/stored-order.json.tmp"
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
  runner_start "typing-$name" /work/browsertype -url "http://${P}dispatch.$NS.svc:8766" \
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
    --argjson rate "$TYPING_RATE" --slurpfile planned <(printf '%s' "$TYPING_PLANNED") "$ONE_DOCUMENT_JQ"'
    ($planned | one("browsertype.json: planned_versions")) as $planned
    | [inputs | capture("^artifact=[^ ]+ peer=[0-9]+ sent=(?<sent>[0-9]+) skipped=(?<skipped>[0-9]+) errors=(?<errors>[0-9]+) ") | map_values(tonumber)] as $l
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
DRIVE_STATE_SCRIPT='if [ -f /work/logs/drive.rc ]; then echo "ended $(cat /work/logs/drive.rc)"; elif grep -Eq "^open-docs: holding [0-9]+ documents, [0-9]+ sockets$" /work/logs/drive.log 2>/dev/null; then echo holding; elif held=$(sed -n "s/^open-docs: holding \([0-9]*\) of \([0-9]*\) documents, \([0-9]*\) of \([0-9]*\) sockets at the warm-up.s end$/\1 \2 \3 \4/p" /work/logs/drive.log 2>/dev/null) && [ -n "$held" ]; then echo "partial $held"; else echo starting; fi'

# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_TERM_SCRIPT='pid=$(cat /work/logs/drive.pid 2>/dev/null) && kill -TERM "$pid" 2>/dev/null; exit 0'

drive_rows() {
  [ -z "$DRIVE_ROWS" ] || return 0
  { DRIVE_READING=$(loadgen_local open-docs-reading) &&
    DRIVE_ROWS=$(jq -er '.rows | length | select(. > 0)' <<<"$DRIVE_READING"); } || {
    note "loadgen open-docs-reading gave no reading with document rows"
    return 1
  }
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

drive_pod_wait() {
  local deadline=$(($(now) + POD_WAIT_SECONDS)) pod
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
      note "the drive's Job $DRIVE_JOB ran no pod within $POD_WAIT_SECONDS s (kubectl -n $NS describe job $DRIVE_JOB says why)"
      return 1
    }
    sleep 3
  done
}

drive_sample_start() {
  local out=$DRIVE_DIR/drive-cgroup.jsonl shell_pid=$BASHPID shell_start
  local -
  set -m
  shell_start=$(proc_start "$shell_pid")
  (set +m; sample_role_loop drive "$out" "$shell_pid" "$shell_start") &
  DRIVE_SAMPLER=$!
}

drive_sample_stop() {
  background_stop "$DRIVE_SAMPLER"
  DRIVE_SAMPLER=""
}

background_stop() {
  local pid=$1
  [ -n "$pid" ] || return 0
  stop_sampler_tree "$pid" "$BASHPID"
  wait "$pid" 2>/dev/null || true
}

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

drive_start() {
  local name=$1 multiple=$2 project=$3 warmup=$4 duration=$5 rate=$6 token secrets url=http://${P}dispatch.$NS.svc:8766 extra=() input
  drive_rows || return 1
  drive_put "$LOADGEN" /work/loadgen || return 1
  drive_exec chmod 755 /work/loadgen || {
    note "chmod of /work/loadgen in the drive's pod failed"
    return 1
  }
  secrets=$RUNNER_SECRETS/drive.$(random_hex 8)
  token=$(state .secrets.dispatch_token) || token=""
  valid hex "$token" || {
    note "$STATE holds no Dispatch agent token of the copy's shape"
    return 1
  }
  input=$token
  if [ -n "$DRIVE_MARKERS" ]; then
    url=http://${P}dispatch-pods.$NS.svc:8766 extra=(-markers -pg-file "$secrets/database-url") input+=$'\n'$(pg_url)
  fi
  drive_exec -i sh -c "$DRIVE_START" sh "$secrets" /work/loadgen open-docs -url "$url" \
    -multiple "$multiple" -project "$project" -token-file "$secrets/dispatch-token" \
    -warmup "$warmup" -duration "$duration" -updates-per-minute "$rate" "${extra[@]}" -out /work/out <<<"$input" || {
    note "open-docs $name: the drive was not started in its pod $DRIVE_POD"
    return 1
  }
  note "open-docs $name: loadgen open-docs started in $DRIVE_POD: $multiple × the $DRIVE_ROWS documents of the reading it carries in project $project, warm-up $warmup, measured $duration, $rate updates a minute on each socket"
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
  local name=$1 deadline=$(($(now) + $2)) partial_ok=${3:-} got held="" docs all sockets total
  while :; do
    got=$(drive_state)
    case $got in
      holding)
        note "open-docs $name: the drive holds its documents, every socket synced"
        return 0
        ;;
      "partial "*)
        read -r docs all sockets total <<<"${got#partial }"
        held="at the warm-up's end it held $docs of $all documents, $sockets of $total sockets"
        if [ -n "$partial_ok" ]; then
          note "open-docs $name: $held; the load starts, and open-docs-judge judges the documents it held"
          return 0
        fi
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
      if [ -n "$held" ]; then
        note "open-docs $name: not every socket of the drive synced within $2 s ($held); its log: $DRIVE_DIR/open-docs.log"
      else
        note "open-docs $name: the drive printed no holding line within $2 s; its log: $DRIVE_DIR/open-docs.log"
      fi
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
  if declare -F prewindow_probe_drive_ended >/dev/null && [ "$DRIVE_RC" = 0 ]; then
    prewindow_probe_drive_ended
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
  $s[0] as $s | $d[0] as $d | $d.mix_file as $mix | ($f[0].reasons // []) as $failed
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
  if jq -nr --slurpfile s "$dir/series.json" --slurpfile d "$dir/open-docs.json" --argjson m "$DRIVE_READING" \
    --slurpfile c <(cat -- "$dir/drive-cgroup.jsonl" 2>/dev/null || true) --rawfile judge <(cat -- "$dir/judge.txt" 2>/dev/null || true) \
    --slurpfile f <(cat -- "$dir/step-failed.json" 2>/dev/null || true) \
    --arg name "$name" --arg run "$RUN" --arg ns "$NS" --argjson multiple "$3" --argjson target "$4" \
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
  drive_rows || return 2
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
    drive_wait_holding "$name" $((warmup + DRIVE_HOLD_MARGIN_SECONDS)) partial; then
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

nats_scale() { workload_patch statefulset "${P}nats" "{\"spec\":{\"replicas\":$1}}"; }

nats_back() {
  nats_scale 3 || {
    note "NATS was not started again; start it with: kubectl -n $NS scale statefulset ${P}nats --replicas 3"
    return 1
  }
  NATS_DOWN=""
  kube_for 660 rollout status "statefulset/${P}nats" --timeout=600s >/dev/null || {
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
  local name=$1 dir=$2 seconds=$3 deadline pods start end servers early=""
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
  servers=$(dispatch_servers) || return 1
  # shellcheck disable=SC2016 # jq's variables
  jq --arg start "$start" --arg end "$end" --argjson requested "$seconds" --argjson servers "$servers" '{window_start: $start, window_end: $end, end: $end,
    requested_s: $requested, run, namespace, dispatch_commit, dispatch_image: .images.dispatch,
    dispatch_replicas: $servers}' "$STATE" >"$dir/meta.json" || return 1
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
  restarts=$(awk -F'\t' '$1 ~ /^(dispatch-)?listener$/ { n[FILENAME] += $4 } END { print n[ARGV[2]] - n[ARGV[1]] }' \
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
    nats_scale 3 || note "NATS is still stopped; start it with: kubectl -n $NS scale statefulset ${P}nats --replicas 3"
  fi
  drive_at_exit
}

open_docs_run() {
  local name=$1 multiple=$2 warmup=$3 duration=$4 rate=$5 nats_down=$6 count=$7 dir=$RUN_DIR/steps/$1 gcp seconds wait_s verdict=0 role
  DRIVE_MARKERS=$8 DRIVE_HANDOVER=$9
  [ ! -e "$dir" ] || die "$dir exists: name another step, or remove it"
  [ -f "$RUN_DIR/seed.json" ] || die "no $RUN_DIR/seed.json: cluster.sh seed first (the drive seeds its issues into the seed's project $DRIVE_PROJECT)"
  run_billing_label_key >/dev/null || return 1
  [ -z "$nats_down$count$DRIVE_MARKERS" ] || pg_in_cluster ||
    die "open-docs: --markers, --nats-down and --count-notifications read the Postgres pod of the copy, and run $RUN's database is in Cloud SQL"
  [ -z "$DRIVE_MARKERS" ] || ! state_is '.layout == "split"' ||
    die "open-docs: --markers dials each Dispatch pod, and under --layout split the worker pods serve no document; bring the copy up with --layout all"
  gcp=$(gcp_project) || die_no_gcp_project open-docs
  seconds=$(($(duration_seconds "$warmup") + $(duration_seconds "$duration") + DRIVE_DEADLINE_SLACK_SECONDS))
  ensure_daemons
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/open-docs"
  drive_rows || die "open-docs $name: the reading loadgen carries has no document target (above)"
  note "open-docs $name: the drive alone at multiple $multiple, the target $((multiple * DRIVE_ROWS)) documents, in project $DRIVE_PROJECT"
  reset_copy "$dir/reset.json"
  [ -z "$DRIVE_MARKERS" ] || apply_manifest dispatch-pods.yaml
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
  for role in ${nats_down:+listener dispatch-listener}; do
    kube_for 660 rollout status "deployment/$P$role" --timeout=600s >/dev/null ||
      record_failure "$dir" open_docs "" "the $role was not ready within 600 s after the NATS outage"
  done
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
    elif ($r == "listener" or $r == "dispatch-listener") and .name == "envoy-listener" then $r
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
    if [ -n "$outage" ] && [[ $role =~ ^(dispatch-)?listener$ ]] && [ "$reason" != OOMKilled ]; then
      note "the $role restarted in the NATS outage, as it does without NATS: restartCount ${was:-0} -> $n"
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
  cpu_p=$(cpu_model "${P}postgres-0" postgres)
  pods=$(jq -c '[.items[] | select(.metadata.deletionTimestamp == null)
    | {pod: .metadata.name, node: .spec.nodeName, containers: [.spec.containers[] | {name, image, resources}]}]' <<<"$COPY_PODS")
  jq --arg version "$version" --arg sha "$sha" --arg cpu_d "$cpu_d" --arg cpu_p "$cpu_p" --slurpfile pods <(printf '%s' "$pods") \
    --arg phase "$phase" --argjson reads "$reads" "$ONE_DOCUMENT_JQ"'
    ($pods | one("the copy meta: pods")) as $pods
    | {namespace, run_id: .run, phase: $phase, reads_only: $reads, dispatch_commit, production_repo, pg_major, images,
      postgres: {version: $version, dump_server_version: .restore.dump_server_version, copy_server_version: .restore.copy_server_version,
        settings_sha256: $sha, settings_file: "postgres-settings.txt", tier: .postgres.tier, cpu: .postgres.cpu, memory: .postgres.memory, volume: .postgres.volume,
        storage_class, settings: .postgres.settings},
      node_cpu_model: {dispatch: $cpu_d, postgres: $cpu_p}, pods: $pods}' "$STATE" >"$file"
}

# server_log_lines POD WORDS [FLAG...]: the lines of a Dispatch pod's log that hold WORDS, each behind its time.
# grep runs in the pod, since an hour's whole log is more than one kubectl exec brings in its time.
server_log_lines() {
  # shellcheck disable=SC2016 # $words, $1 and $@ are the pod's sh's
  kube_read exec "$1" -c envoy-dispatch -- sh -c 'words=$1; shift; "$@" | grep -F -- "$words"' sh "$2" "${SERVER_LOG_READ[@]}" -timestamps "${@:3}" 2>/dev/null
}

server_log_since() {
  kube exec "$1" -c "$2" -- "${SERVER_LOG_READ[@]}" -since-time="$3" >"$4" 2>"$4.said" ||
    note "${4##*/} does not hold the whole log of $1 since $3: $(server_log_said "$4.said")"
}

server_log_typed() {
  awk '{
    said = ""
    if (match($0, /[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9][.0-9]*(Z|[-+][0-9][0-9]:[0-9][0-9])/)) said = " " substr($0, RSTART, RLENGTH)
    if (match($0, /(search index |index=)search_items_[a-z0-9_]+/)) {
      name = substr($0, RSTART, RLENGTH)
      sub(/^(search index |index=)/, "", name)
      said = said " index=" name
    }
    if (match($0, /migrate database: (apply migration )?[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9](_[a-z0-9_]+)?/)) {
      name = substr($0, RSTART, RLENGTH)
      sub(/^migrate database: (apply migration )?/, "", name)
      said = said " migration=" name
    }
    if (match($0, /SQLSTATE [0-9A-Z][0-9A-Z][0-9A-Z][0-9A-Z][0-9A-Z]/)) said = said " " substr($0, RSTART, RLENGTH)
    print substr(said, 2)
  }'
}

server_log_said() { grep -v '^command terminated with exit code ' "$1" | tail -n 1; }

server_log_stopped() { [ -n "${RUN_DIR:-}" ] && cat -- "$RUN_DIR"/tmp/*.log-stopped 2>/dev/null | grep -m1 .; }

save_pod_logs() {
  local dir=$1 since=$2 pod role i pids=() logs=() pods
  pods=$(running_pods "$COPY_PODS" dispatch)
  for pod in $pods; do
    logs+=("$dir/$pod.log")
    server_log_since "$pod" envoy-dispatch "$since" "$dir/$pod.log" &
    pids+=($!)
  done
  for role in listener dispatch-listener; do
    pod=$(running_pod "$COPY_PODS" "$role")
    [ -n "$pod" ] || continue
    server_log_since "$pod" envoy-listener "$since" "$dir/$role.log" &
    pids+=($!)
  done
  for i in 0 1 2; do
    kube logs "${P}nats-$i" -c nats --since-time="$since" >"$dir/nats-$i.log" 2>&1 &
    pids+=($!)
  done
  wait "${pids[@]}" || true
  case ${#logs[@]} in
    0) ;;
    1) mv -- "${logs[0]}" "$dir/dispatch.log" ;;
    *) cat -- "${logs[@]}" >"$dir/dispatch.log" ;;
  esac
  ! pg_in_cluster || pg_log_read "$dir/postgres.log" || note "step ${dir##*/}: $PG_LOG_WHY, so the step keeps no postgres.log"
}

run_step() {
  local name=$1 factor=$2 duration=$3 reads=$4 phase=$5 schedule=${6:-}
  local scheduled=()
  several_servers_refuse "step $name" "a step's cgroup.json takes the samples of the role dispatch as one server's, so it would give a wrong CPU"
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
    -seed /work/seed.json -copy-meta "/work/meta/$name.json" -build-commit "$(state .dispatch_commit)" -harness-commit "${LOADTEST_CLUSTER_COMMIT:-}" \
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
  pg_log_start "$dir/postgres.log"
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
  local cpu=$1 gi=$2 class=${3:-} tier got want
  tier=$(pg_tier "$cpu" "$gi")
  # shellcheck disable=SC2016 # $tier and $class are jq's variables
  state_set '.postgres = $tier + {volume: .postgres.volume, log_volume: .postgres.log_volume,
    compute_class: (if $class == "" then .postgres.compute_class elif $class == "none" then null else $class end), claim_multiple: .postgres.claim_multiple}' \
    --argjson tier "$tier" --arg class "$class"
  stop_copy
  apply_manifest postgres.yaml
  kube_for $((POD_WAIT_SECONDS + 60)) rollout status "statefulset/${P}postgres" --timeout="${POD_WAIT_SECONDS}s" >/dev/null ||
    die "the Postgres StatefulSet did not roll out within $((POD_WAIT_SECONDS / 60)) min"
  kube_for $((POD_WAIT_SECONDS + 60)) wait --for=condition=Ready "pod/${P}postgres-0" --timeout="${POD_WAIT_SECONDS}s" >/dev/null ||
    die "${P}postgres-0 was not ready within $((POD_WAIT_SECONDS / 60)) min"
  want="$((cpu * 100000)) 100000"
  got=$(kube_read exec "${P}postgres-0" -c postgres -- cat /sys/fs/cgroup/cpu.max) || die "reading ${P}postgres-0's cpu.max failed"
  [ "$got" = "$want" ] || die "${P}postgres-0's cpu.max reads '$got', not '$want'"
  pg_as_production
  save_pg_settings "$RUN_DIR/postgres-settings.txt"
  note "Postgres at $(state .postgres.tier), ComputeClass $(state '.postgres.compute_class // "none"'): cpu.max $got; SHOW ALL in $RUN_DIR/postgres-settings.txt"
}


replay_manifest_valid() {
  [ -f "$1" ] || die "no replay manifest at $1"
  [ "$(jq -r .schema "$1" 2>/dev/null)" = 1 ] || die "$1 is not a schema 1 replay manifest"
}

replay_default_manifest() {
  "$1" replay-input manifest >"$2" && [ -s "$2" ] ||
    die "loadgen replay-input manifest printed no replay manifest"
  replay_manifest_valid "$2"
}

replay_seed_refusal() {
  if [ "$(jq '.seed == null' "$1")" = true ]; then
    printf "the manifest %s names no seed (seed is null): INFRA-639's seed is not uploaded yet\n" "${1##*/}"
    return 0
  fi
  jq -r '(keys - ["bundle", "project", "schema", "seed", "window"]) as $top
    | .seed
    | (keys - ["bytes", "check", "compression", "counts", "creator_event_prepared", "dispatch_commit", "dispatch_tree", "dump_sha256", "go_version",
        "keys_file", "migration", "parts", "patch", "patch_sha256", "postgres_version", "seed_seconds", "unindexed_documents"]) as $own
    | .check as $c
    | [(($top + ($own | map("seed." + .)))[] | "the manifest has the unknown field \(.)"),
       (if has("creator_event_prepared") and (.creator_event_prepared | type) != "boolean"
          then "seed.creator_event_prepared is \(.creator_event_prepared | tojson), not true or false" else empty end),
       (if has("unindexed_documents") and (.unindexed_documents | type != "number" or . < 0 or . != floor)
          then "seed.unindexed_documents is \(.unindexed_documents | tojson), not a whole number of 0 or more" else empty end),
       (if ((has("creator_event_prepared") | not) or .creator_event_prepared == false) and (.counts.projects? // 1) != 1
          then "the seed holds \(.counts.projects) projects and its creator event is not prepared (seed.creator_event_prepared), and loadgen prepares a seed of one project alone" else empty end)]
    | if length > 0 then join("; ")
    elif ($c | type) != "object" then "the manifest'"'"'s seed has no check"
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
  if pg_has_table "$db" block_grammar_owed; then counts="${counts:+$counts+}(select count(*) from block_grammar_owed)"; fi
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

replay_prepare_first_count() {
  local rc
  endpoints replay-first-count
  runner_start -c "$JOB_SECRETS" replay-first-count /work/loadgen seed-finish -pg-file "$JOB_SECRETS/pg-url" -only search_upkeep -timeout 15m
  rc=$(runner_wait replay-first-count 1200)
  [ "$rc" = 0 ] || die "the search upkeep's first count on the seed did not end (loadgen seed-finish -only search_upkeep ended with $rc), so no template was made; see $RUN_DIR/logs/replay-first-count.log"
}

replay_prepare_start_dispatch() {
  local seconds=$1
  copy_is_ours "deployment ${P}dispatch" ||
    die "refusing to scale deployment ${P}dispatch to 1 in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  if state_is '.migrate_step // false'; then
    if state_is '.migrate_job != false'; then
      migrate_job_run "${P}dispatch" || die "replay-prepare: $MIGRATE_ERROR"
    else
      migrate_job_skipped dispatch "the build's servers" || die "replay-prepare: $MIGRATE_ERROR"
    fi
  fi
  copy_server_change dispatch "" 1 kube scale deployment "${P}dispatch" --replicas 1 >/dev/null ||
    die "kubectl could not scale deployment ${P}dispatch to 1"
  kube_for $((seconds + 60)) rollout status "deployment/${P}dispatch" --timeout="${seconds}s" >/dev/null ||
    die "deployment ${P}dispatch was not ready within $seconds s (kubectl -n $NS describe deployment ${P}dispatch says why)"
}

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

replay_prepare_move_ids() { replay_move_ids replay-prepare replay_pod_at replay_pod_write; }
replay_pod_at() { psql_at dispatch "$1"; }
replay_pod_write() { psql_write dispatch "$1"; }

replay_prepare_run() {
  local manifest=$1 from_dir=$2 rdir=$RUN_DIR/replay rec=$RUN_DIR/replay-prepared.json
  local dump_sha build_versions creator_sql fixture_preparation t0 total0=$EPOCHREALTIME
  dump_sha=$(jq -er .seed.dump_sha256 "$manifest") || die "reading the replay seed's dump checksum failed"
  if [ -z "$IN_CLUSTER" ]; then
    build_versions=$(commit_migration_versions "$REPO_DIR" "$(state .dispatch_commit)")
    seed_reuse_check "$build_versions" "$(jq -er .seed.migration "$manifest")" "manifest $manifest" manifest
  fi
  creator_sql=$(loadgen_local replay-creator-sql -seed-dump-sha256 "$dump_sha") ||
    die "replay-prepare: the seed is not the immutable fixture loadgen can prepare; nothing was changed"
  cp -- "$manifest" "$RUN_DIR/replay-manifest.json"
  if [ -f "$rec" ] && jq -e --arg sha "$dump_sha" '.seed_dump_sha256 == $sha and .fixture_preparation.ran == true and .fixture_preparation.seed_dump_sha256 == $sha and .fixture_preparation.events_changed == 1' "$rec" >/dev/null && db_exists "$REPLAY_TEMPLATE"; then
    template_guard "$REPLAY_TEMPLATE" "$(state .dispatch_commit)"
    note "replay-prepare: the template $REPLAY_TEMPLATE of seed dump $dump_sha exists ($rec); reused"
    return 0
  fi
  ensure_daemons

  local s_inputs s_stream s_restore s_migrate s_backfill s_upkeep s_vacuum s_checksum bundle_meta_sha seed_parts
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
  # shellcheck disable=SC2016 # $t is jq's variable
  state_set '.made_up_template = $t' --arg t "$REPLAY_TEMPLATE"
  psql_write postgres 'create database dispatch' >/dev/null || die "create database dispatch failed"
  t0=$EPOCHREALTIME
  note "streaming the seed dump (sha256 $dump_sha) into ${P}postgres-0:$REPLAY_POD_DUMP"
  # shellcheck disable=SC2016 # expanded by the pod's sh
  cat -- "${seed_parts[@]}" | postgres_exec -t 3600 -i sh -c 'cat >"$1"' sh "$REPLAY_POD_DUMP" ||
    die "streaming the seed dump into the Postgres pod failed"
  local got
  got=$(kube_for 900 exec "${P}postgres-0" -c postgres -- sha256sum "$REPLAY_POD_DUMP" | cut -d' ' -f1)
  [ "$got" = "$dump_sha" ] || die "the dump in the Postgres pod has sha256 '$got', not the manifest's $dump_sha"
  s_stream=$(elapsed_since "$t0")
  t0=$EPOCHREALTIME
  local log=$RUN_DIR/logs/replay-restore.log
  note "PGOPTIONS='-c max_parallel_maintenance_workers=0' pg_restore --no-owner --no-privileges -j 8 of the seed dump into database dispatch; log $log"
  make_request_roles psql_write postgres
  if ! postgres_exec -t 7200 env PGOPTIONS='-c max_parallel_maintenance_workers=0' pg_restore --no-owner --no-privileges -j 8 -U dispatch -d dispatch "$REPLAY_POD_DUMP" >"$log" 2>&1; then
    postgres_exec rm -f "$REPLAY_POD_DUMP" >/dev/null ||
      note "removing $REPLAY_POD_DUMP from the Postgres pod failed too; it stays there"
    die "pg_restore of the replay seed failed ($(failure_facts "$log")); its private log is $log"
  fi
  postgres_exec rm -f "$REPLAY_POD_DUMP" ||
    die "removing $REPLAY_POD_DUMP from the Postgres pod failed"
  local before want_before
  before=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the restored seed's migration failed"
  want_before=$(jq -r .seed.migration "$manifest")
  [ "$before" = "$want_before" ] || die "the restored seed is at migration $before, the manifest says $want_before"
  seed_guard dispatch "$(state .dispatch_commit)"
  creator_sql=$(loadgen_local replay-creator-sql -seed-dump-sha256 "$got") ||
    die "replay-prepare: the verified dump is not the permitted immutable fixture"
  fixture_preparation=$(postgres_exec psql -X -U dispatch -d dispatch -v ON_ERROR_STOP=1 -qAt -c "$creator_sql") ||
    die "replay-prepare: preparing the restored immutable seed fixture before migration failed"
  jq -e --arg sha "$got" '.ran == true and .seed_dump_sha256 == $sha and .project == "LINUX" and .person == "person-seed" and .events_changed == 1' <<<"$fixture_preparation" >/dev/null ||
    die "replay-prepare: fixture preparation returned no verified changed-event record"
  note "replay-prepare: fixture preparation $fixture_preparation"
  replay_prepare_move_ids
  s_restore=$(elapsed_since "$t0")

  t0=$EPOCHREALTIME
  nats_purge
  listener_start
  note "starting Dispatch at $(state .dispatch_commit) on the seed (migration $before); it migrates it forward"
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
  t0=$EPOCHREALTIME
  put_loadgen
  replay_prepare_first_count
  s_upkeep=$(elapsed_since "$t0")
  wait_dispatch_quiet
  stop_copy

  t0=$EPOCHREALTIME
  psql_maintenance dispatch 'vacuum analyze' >/dev/null || die "vacuum analyze of database dispatch failed"
  s_vacuum=$(elapsed_since "$t0")
  local after checksum
  after=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the migrated seed's migration failed"
  t0=$EPOCHREALTIME
  checksum=$(replay_checksum dispatch) || die "loadgen replay-checksum of the restored template failed"
  s_checksum=$(elapsed_since "$t0")
  psql_write postgres "alter database dispatch rename to $REPLAY_TEMPLATE" >/dev/null || die "renaming dispatch to $REPLAY_TEMPLATE failed"
  jq -n --arg template "$REPLAY_TEMPLATE" --arg manifest "${manifest##*/}" --arg dump "$dump_sha" \
    --arg tar "$(jq -r .bundle.tar_zst_sha256 "$manifest")" --arg meta "$bundle_meta_sha" \
    --arg commit "$(state .dispatch_commit)" --arg image "$(state .images.dispatch)" \
    --argjson before "$before" --argjson after "$after" --argjson schema "$schema" --argjson checksum "$checksum" \
    --arg pg "$(psql_at postgres 'select version()')" --arg at "$(utc_now)" \
    --argjson inputs "$s_inputs" --argjson stream "$s_stream" --argjson restore "$s_restore" \
    --argjson migrate "$s_migrate" --argjson backfill "$s_backfill" --argjson upkeep "$s_upkeep" --argjson quiet "$QUIET_SECONDS" \
    --argjson vacuum "$s_vacuum" --argjson csum "$s_checksum" --argjson total "$(elapsed_since "$total0")" \
    --argjson fixture "$fixture_preparation" \
    --argjson excluded "$BLOCK_INDEX_EXCLUDED" \
    '{template: $template, manifest: $manifest, seed_dump_sha256: $dump, bundle_tar_zst_sha256: $tar,
      bundle_meta_sha256: $meta, dispatch_commit: $commit, dispatch_image: $image,
      migration_before: $before, migration_after: $after, schema_version: $schema, checksum: $checksum,
      postgres_version: $pg, prepared_at: $at, fixture_preparation: $fixture, block_index_excluded: $excluded,
      seconds: {inputs: $inputs, stream: $stream, restore: $restore, migrate: $migrate, backfill: $backfill, search_upkeep: $upkeep,
        quiet: $quiet, vacuum: $vacuum, checksum: $csum, total: $total}}' >"$rec"
  note "replay-prepare done: template $REPLAY_TEMPLATE; $(jq -c '{migration_before, migration_after, schema_version, checksum, fixture_preparation, seconds}' "$rec")"
}

replay_residual_notes() {
  loadgen_local replay-input residual || return 1
  { if [ -f "$1" ]; then cat -- "$1"; else echo null; fi; } | jq -r '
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
  replay_residual_notes "$RUN_DIR/replay-manifest.json" >"$notes" || return 1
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
  template_guard "$REPLAY_TEMPLATE" "$(state .dispatch_commit)"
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
  kube exec "$RUNNER_POD" -c runner -- /work/loadgen replay-verify-bundle -dir /work/bundle >/dev/null ||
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
    -rng-seed 1 -warmup 30s -copy-meta "/work/meta/$name.json" -build-commit "$(state .dispatch_commit)" -harness-commit "${LOADTEST_CLUSTER_COMMIT:-}" "${ENDPOINTS[@]}"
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
  down_disturbed_pods
  kube delete jobs -l "$RUN_LABEL=$RUN" --ignore-not-found --cascade=foreground --wait=false >/dev/null ||
    die "kubectl delete of run $RUN's runner Job failed"
  kube delete "$DELETE_KINDS" -l "$RUN_LABEL=$RUN,dispatch-loadtest/role!=recall-evidence" --ignore-not-found --wait=false >/dev/null ||
    die "kubectl delete of run $RUN's objects failed"
  deadline=$((EPOCHSECONDS + 900))
  while :; do
    listing=$(kube get "$COPY_KINDS" -l "$RUN_LABEL=$RUN,dispatch-loadtest/role!=recall-evidence" -o name) || listing="(kubectl get failed)"
    [ -n "$listing" ] || break
    ((EPOCHSECONDS < deadline)) || die "15 min after the delete, run $RUN still has: $(tr '\n' ' ' <<<"$listing")"
    sleep 5
  done
  printf '$ kubectl -n %s get %s -l %s=%s,dispatch-loadtest/role!=recall-evidence\n' "$NS" "$COPY_KINDS" "$RUN_LABEL" "$RUN"
  kube get "$COPY_KINDS" -l "$RUN_LABEL=$RUN,dispatch-loadtest/role!=recall-evidence" 2>&1
}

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


cmd_up() {
  dispatch_env_split "$@"
  parse "$UP_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  trap up_exit EXIT
  exit_on_signal
  up_run
  trap - EXIT
}

exit_on_signal() {
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'hub_store_stop_say; exit 143' TERM
}

up_exit() {
  local rc=$?
  checker_tmp_remove
  if ((rc != 0)) && [ -n "${RUN_TAKEN:-}" ]; then
    note "up failed after it took the lock for run $RUN; cluster.sh down --namespace $NS --run $RUN removes what it made"
  fi
}

session_opts() {
  local name
  RUN_BILLING_LABEL_KEY=${LOADTEST_BILLING_LABEL_KEY:-}
  if [[ -n $RUN_BILLING_LABEL_KEY ]]; then
    valid billing_label_key "$RUN_BILLING_LABEL_KEY" ||
      die "up: LOADTEST_BILLING_LABEL_KEY '$RUN_BILLING_LABEL_KEY' is not an available Kubernetes label key"
  elif [[ -n ${OPT[attribute-spend]:-} ]]; then
    die "up: --attribute-spend requires a nonempty LOADTEST_BILLING_LABEL_KEY"
  fi
  RUN_SESSION="" RUN_SESSION_FROM=""
  for name in OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID; do
    [ -n "${!name:-}" ] || continue
    valid label_value "${!name}" ||
      die "up: $name '${!name}' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit); set $name to the session's id, or unset it"
    RUN_SESSION=${!name} RUN_SESSION_FROM=$name
    break
  done
  [[ -z $RUN_BILLING_LABEL_KEY || -n $RUN_SESSION ]] ||
    die "up: LOADTEST_BILLING_LABEL_KEY requires a session in OMP_SESSION_ID, DISPATCH_SESSION_ID or PI_SESSION_ID"
}

up_session() {
  session_opts
  if [[ -z $RUN_BILLING_LABEL_KEY ]]; then
    note "LOADTEST_BILLING_LABEL_KEY is empty or unset, so the copy's pods carry no billing label"
    return
  fi
  note "the copy's pods carry $RUN_BILLING_LABEL_KEY=$RUN_SESSION ($RUN_SESSION_FROM) for spend attribution"
}

resolve_runner_pod() {
  local out
  out=$(kube get pod -l "job-name=${P}runner" --field-selector status.phase=Running -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}') ||
    die "up: kubectl could not read the runner Job's pod in $NS"
  local -a pods=()
  local p
  while IFS= read -r p; do [ -z "$p" ] || pods+=("$p"); done <<<"$out"
  ((${#pods[@]} == 1)) ||
    die "up: the runner Job has ${#pods[@]} running pods (${pods[*]:-none}), not the one that runs loadgen"
  RUNNER_POD=${pods[0]}
  # shellcheck disable=SC2016 # $p is a jq variable
  state_set '.runner_pod = $p' --arg p "$RUNNER_POD"
  note "the runner Job's pod is $RUNNER_POD; every exec and cp of this run names it"
}

UP_LAYOUT_FLAGS="layout dispatch-replicas api-replicas api-cpu api-memory api-pools worker-replicas worker-cpu worker-memory worker-pools"
UP_SAMPLE_FLAGS="chat-sample gateway-sample broker-sample merge-window-sample identity-sample legion-sample file-store-sample"
UP_VALUE_FLAGS="namespace storage-class dispatch-commit dispatch-image pg-major production-repo pg-volume pg-log-volume source-size-gib claim-multiple pg-cpu pg-memory pg-compute-class dispatch-cpu dispatch-memory runner-cpu runner-memory runner-compute-class ${LISTENER_SIZE_FLAGS[*]} listener-image nats-image nats-volume stored-order-source stored-order-checker-commit browsertype-commit database db-host db-port db-instance db-login-secret prod-address instance-prefix github-fake github-fake-image github-fake-graphql-costs chat-no-record gateway-no-record broker-no-record merge-window-no-record identity-no-record grace-seconds prestop-seconds outbox-lane-window migrate-deadline unindexed-documents file-store-no-record file-store-latency mix $UP_SAMPLE_FLAGS $UP_LAYOUT_FLAGS"
UP_BOOLEAN_FLAGS="no-migrate-job bus-allow-batched db-empty attribute-spend"
REPLAY_MIX_VALUE_FLAGS="public-projects mix mix-top-up mix-items agent-sessions search-profile hot-set-relations graph-kinds rate-multiple session-multiple registered-session-multiple mix-hour create-project duration schedule schedule-start-minute probe fault-delay fault-plant kill-at kill rollout-at to-commit to-image drain-at drain rollback-after-ddl fleet fleet-image mix-change merges-per-day merge-views background-multiple embed-sample embed-no-record embed-query-delays production-answers production-tables stub-embed-latency stub-embed-documents-latency phase-duration phase-pending embed-pending background-base webhook-rates webhook-hour webhook-rate-multiple webhook-no-record production-peak ci-lane ci-backfill-commit ci-backfill-image ci-backfill-check report-note db-reading tree-fill-wait goroutine-interval"
REPLAY_MIX_VALUE_FLAGS+=" pod-clocks phase-mix share plan warmup search-header"

layout_opts() {
  local memory=$1 cpu=${OPT[dispatch-cpu]:-$DISPATCH_CPU_DEFAULT} role f api worker
  valid dispatch_cpu "$cpu" || die "up: --dispatch-cpu '$cpu' is not whole cores from 1 to 99 or millicores (for example 9 or 7500m; default $DISPATCH_CPU_DEFAULT): Dispatch's CPU request and limit"
  LAYOUT=${OPT[layout]:-all}
  case $LAYOUT in
    all)
      for role in api worker; do
        for f in replicas cpu memory pools; do
          [ -z "${OPT[$role-$f]:-}" ] || die "up: --$role-$f is only for --layout split, where the $role role has a Deployment of its own"
        done
      done
      LAYOUT_DEPLOYMENTS="[$(layout_role dispatch "${P}dispatch" all "$memory")]"
      ;;
    split)
      [ -z "${OPT[dispatch-replicas]:-}" ] ||
        die "up: --dispatch-replicas is only for --layout all, whose servers each run every role; --layout split takes --api-replicas and --worker-replicas"
      api=$(layout_role api "${P}dispatch" api,rooms "$memory")
      worker=$(layout_role worker "$DISPATCH_WORKER" worker "$memory")
      LAYOUT_DEPLOYMENTS="[$api,$worker]"
      ;;
    *) die "up: --layout '$LAYOUT' is not all (one Deployment of every role) or split (a Deployment of api,rooms and one of worker)" ;;
  esac
}

layout_settings_check() {
  local image=$1 want=() lacks made
  mapfile -t want < <(jq -r '"DISPATCH_ROLES", ([.deployments[].pools | keys[]] | unique[])' "$STATE")
  lacks=$(settings_lacking "${want[@]}") || die "up: reading the run's settings table from state.json failed"
  [ -n "$lacks" ] || return 0
  made="the lock $LOCK, the run's Secrets, "
  [ "$DATABASE" = cloudsql ] || made+="the Postgres StatefulSet, "
  made+="the NATS hub, the token issuer and the two listeners"
  die "up: --layout split sets ${want[*]}, and the image $image lists no $lacks in its settings table (envoy-dispatch settings, read by its probe), so each of its pods would run every role and no role's pools; stopped before any Dispatch Deployment or migrate Job. The run has made $made: cluster.sh down --namespace $NS --run $RUN removes them"
}

layout_role() {
  local role=$1 name=$2 roles_csv=$3 replicas=${OPT[$1-replicas]:-1} cpu=${OPT[$1-cpu]:-${OPT[dispatch-cpu]:-$DISPATCH_CPU_DEFAULT}}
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

cloudsql_opts() {
  DATABASE=${OPT[database]:-incluster}
  local f
  case $DATABASE in
    incluster)
      for f in db-host db-port db-instance db-login-secret prod-address instance-prefix db-empty; do
        [ -z "${OPT[$f]:-}" ] || die "up: --$f is only for --database cloudsql"
      done
      return 0
      ;;
    cloudsql)
      [ -z "${OPT[bus-allow-batched]:-}" ] ||
        die "up: --bus-allow-batched sets allow_batched once the listener has made ENVOY_NOTIFICATIONS and before Dispatch starts, which up does only with --database incluster; under --database cloudsql up starts neither"
      ;;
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

up_run() {
  local sc=${OPT[storage-class]:-} commit=${OPT[dispatch-commit]:-} major=${OPT[pg-major]:-}
  local so_source=${OPT[stored-order-source]:-} so_checker=${OPT[stored-order-checker-commit]:-} bt_commit=${OPT[browsertype-commit]:-}
  local pg_volume=${OPT[pg-volume]:-$PG_VOLUME_DEFAULT} pg_log_volume=${OPT[pg-log-volume]:-$PG_LOG_VOLUME_DEFAULT} dispatch_memory=${OPT[dispatch-memory]:-$DISPATCH_MEMORY_DEFAULT}
  local pg_cpu=${OPT[pg-cpu]:-$PG_CPU_DEFAULT} pg_memory=${OPT[pg-memory]:-$PG_MEMORY_DEFAULT}
  local pg_class=${OPT[pg-compute-class]:-$PG_COMPUTE_CLASS_DEFAULT}
  [ "$pg_class" != none ] || pg_class=""
  local runner_cpu=${OPT[runner-cpu]:-$RUNNER_CPU_DEFAULT} runner_memory=${OPT[runner-memory]:-$RUNNER_MEMORY_DEFAULT} runner_class=${OPT[runner-compute-class]:-none}
  [ "$runner_class" != none ] || runner_class=""
  PRODUCTION_REPO=${OPT[production-repo]:-}
  local tool tools=(kubectl jq curl gh go git setsid timeout sha256sum awk tar gzip base64)
  [ -z "$IN_CLUSTER" ] || tools=(kubectl jq curl setsid timeout sha256sum awk tar gzip base64)
  for tool in "${tools[@]}"; do
    command -v "$tool" >/dev/null || die "up needs $tool on PATH"
  done
  [ -n "$sc" ] || die "up: --storage-class is required (for GKE: premium-rwo)"
  valid storage_class "$sc" || die "up: --storage-class '$sc' is not a storage class name"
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
  else
    valid volume "$pg_volume" ||
      die "up: --pg-volume '$pg_volume' is not a whole number of Gi (for example $PG_VOLUME_DEFAULT)"
  fi
  if [ -n "${OPT[from-snapshot]:-}" ]; then
    pg_volume=$(snapshot_volume "${OPT[from-snapshot]}") || exit 1
    valid volume "$pg_volume" || die "up: the size '$pg_volume' of VolumeSnapshot ${OPT[from-snapshot]} is not a whole number of Gi"
  fi
  valid volume "$pg_log_volume" ||
    die "up: --pg-log-volume '$pg_log_volume' is not a whole number of Gi (default $PG_LOG_VOLUME_DEFAULT): the claim that holds Postgres's own log while its pod runs"
  nats_image_check up
  hub_claim_given up "$HUB_CLAIM_FLOOR_GI" "the hub's own state, its KV buckets and its Raft logs take that much before a run's writes"
  valid cpu "$pg_cpu" || die "up: --pg-cpu '$pg_cpu' is not a whole number of CPUs from 1 to 99 (default $PG_CPU_DEFAULT): the Postgres pod's tier"
  valid memory "$pg_memory" || die "up: --pg-memory '$pg_memory' is not a whole number of Gi (default $PG_MEMORY_DEFAULT): the Postgres pod's tier"
  [ -z "$pg_class" ] || valid label_value "$pg_class" ||
    die "up: --pg-compute-class '$pg_class' is not a ComputeClass name, or none (default $PG_COMPUTE_CLASS_DEFAULT)"
  valid cpu "$runner_cpu" || die "up: --runner-cpu '$runner_cpu' is not a whole number of CPUs from 1 to 99 (default $RUNNER_CPU_DEFAULT): the pod that drives the load"
  valid dispatch_memory "$runner_memory" ||
    die "up: --runner-memory '$runner_memory' is not a whole number of Gi from 1 to 96 (for example 40Gi; default $RUNNER_MEMORY_DEFAULT): the runner's memory request and limit"
  [ -z "$runner_class" ] || valid label_value "$runner_class" ||
    die "up: --runner-compute-class '$runner_class' is not a ComputeClass name, or none (default none)"
  valid dispatch_memory "$dispatch_memory" ||
    die "up: --dispatch-memory '$dispatch_memory' is not a whole number of Gi from 1 to 96 (for example 21Gi; default $DISPATCH_MEMORY_DEFAULT): Dispatch's memory request and limit"
  layout_opts "$dispatch_memory"
  local lane_window=${OPT[outbox-lane-window]:-}
  [ -z "$lane_window" ] || valid lane_window "$lane_window" ||
    die "up: --outbox-lane-window '$lane_window' is not a whole number from 1 to 1000, the range of Dispatch's DISPATCH_OUTBOX_LANE_WINDOW: the server refuses any other value and does not start"
  local listener_sizes
  listener_sizes=$(listener_sizes up) || exit 1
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
    *) die "up: --pg-major '$major' is not 18, the only major with a pinned Postgres image and pinned builds of pgvector and pg_textsearch" ;;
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
  if [ -n "${OPT[mix]:-}" ]; then
    [ -f "${OPT[mix]}" ] || die "up: --mix '${OPT[mix]}' is not a file"
    forward_merge_needed up "${OPT[mix]}" "${OPT[github-fake]:-}" "the run"
  fi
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

  local prod_major listener_ref=${OPT[listener-image]:-}
  if [ -n "$IN_CLUSTER" ]; then
    [ -n "$listener_ref" ] || die "up (in-cluster): --listener-image <ref> is required: in-cluster mode reads no production Pulumi file over gh"
  else
    prod_major=$(production_file dispatch/database.go | sed -n 's/^[[:space:]]*databaseVersion[[:space:]]*=[[:space:]]*"POSTGRES_\([0-9][0-9]*\)".*$/\1/p' | head -n1)
    [ -n "$prod_major" ] || die "up: $PRODUCTION_REPO main's dispatch/database.go holds no databaseVersion = \"POSTGRES_<n>\""
    [ "$prod_major" = "$major" ] || die "up: --pg-major $major differs from production's Postgres $prod_major ($PRODUCTION_REPO main, dispatch/database.go databaseVersion POSTGRES_$prod_major); the copy runs production's major"
    if [ -z "$listener_ref" ]; then
      listener_ref=$(production_file dispatch/Pulumi.prod.yaml | sed -n 's/^[[:space:]]*[A-Za-z0-9_.-]*:listenerImage:[[:space:]]*"\{0,1\}\([^"[:space:]]*\)"\{0,1\}.*$/\1/p' | head -n1)
      [ -n "$listener_ref" ] || die "up: $PRODUCTION_REPO main's dispatch/Pulumi.prod.yaml holds no <project>:listenerImage; give --listener-image"
    fi
  fi

  valid image "${LOADTEST_IMAGE:-}" ||
    die "up: LOADTEST_IMAGE '${LOADTEST_IMAGE:-}' is not registry/repository@sha256:<digest>: the image whose loadgen keeps the servers' logs (run-job sets it)"
  valid log_run "${LOADTEST_LOG_RUN:-}" ||
    die "up: LOADTEST_LOG_RUN '${LOADTEST_LOG_RUN:-}' is not i<4 digits>-<number>: the run that the servers' lines name"
  local dispatch_image listener_image pg_image socat_image runner_image nats_images
  dispatch_image=$(image_for_commit "$commit")
  [ -z "${OPT[seed-image]:-}" ] || dispatch_image=${OPT[seed-image]}
  listener_image=$(resolve_image "$listener_ref") || die "up: the listener image does not resolve"
  pg_image=$(resolve_image "$PG_IMAGE") || die "up: the Postgres image does not resolve"
  socat_image=$(resolve_image "$SOCAT_IMAGE") || die "up: the pprof sidecar image does not resolve"
  runner_image=$(resolve_image "$RUNNER_IMAGE") || die "up: the runner image does not resolve"
  nats_images=$(nats_manifest_images "${OPT[nats-image]:-}") || die "up: manifests/nats.yaml names an image that does not resolve"

  if [ -z "$IN_CLUSTER" ]; then
    stored_order_build "$commit" "$so_source" "$so_checker"
  else
    (umask 077 && mkdir -p -- "$CLUSTER_ROOT") || die "up: cannot create $CLUSTER_ROOT"
    CHECKER_TMP=$(mktemp -d "$CLUSTER_ROOT/.checker.XXXXXX") || die "up: cannot create a scratch directory in $CLUSTER_ROOT"
    STORED_ORDER_STATE=null
  fi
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
  local named_days='{}' flag day
  # shellcheck disable=SC2086 # one flag a word
  [ -z "${OPT[mix]:-}" ] || named_day_check up mix $UP_SAMPLE_FLAGS
  for flag in $UP_SAMPLE_FLAGS; do
    [ -n "${OPT[$flag]:-}" ] || continue
    day=$(named_day "${OPT[$flag]}" file) || die "up: --$flag '${OPT[$flag]}' states no named day (from and to, or day)"
    # shellcheck disable=SC2016 # $f and $d are jq's variables
    named_days=$(jq -c --arg f "$flag" --arg d "$day" '. + {($f): $d}' <<<"$named_days")
  done
  local copy_record=${OPT[reuse-copy]:-${OPT[copy-record]:-}}
  [ -z "$copy_record" ] || [ -n "${OPT[tree-fill-wait]+set}" ] || copy_ready_named "$CMD" "$copy_record" "$REPLAY_BASE_BUILD"
  replay_mix_load_check "$CMD" "$CHECKER_TMP/loadgen" "$copy_record"
  [ "$CMD" != shape ] || shape_later_plans_check "$CHECKER_TMP/loadgen" "${OPT[reuse-copy]}" || exit 1
  if [ "$CMD" = all ] && [ -z "${OPT[manifest]:-}" ]; then
    replay_default_manifest "$CHECKER_TMP/loadgen" "$CHECKER_TMP/replay-default.json"
    [ "$(jq '.seed == null' "$CHECKER_TMP/replay-default.json")" = true ] || [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
      die "all: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none)"
  fi

  [ -z "${UP_CHECK_ONLY:-}" ] || return 0
  local claims=() hub_pod
  [ "$DATABASE" = cloudsql ] || claims+=("${P}data-${P}postgres-0 ${pg_volume%Gi}" "${P}postgres-0-private-log ${pg_log_volume%Gi}")
  for hub_pod in "${HUB_PODS[@]}"; do claims+=("${P}nats-js-$P$hub_pod $HUB_CLAIM_GI"); done
  claims_fit up "$sc" "$HUB_CLAIM_WHY" "${claims[@]}"

  set_run "lt-$(date -u +%Y%m%dt%H%M%S)-$(random_hex 2)"
  kube_lock_take
  RUN_TAKEN=1
  note "took the lock $LOCK in $NS for run $RUN"
  (umask 077 && mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps")
  register_command
  [ -n "$IN_CLUSTER" ] || mv -- "$CHECKER_TMP/envoy-dispatch" "$STORED_ORDER_BIN" || die "moving the stored-order checker into $STORED_ORDER_BIN failed"
  [ -z "$bt_commit" ] || mv -- "$CHECKER_TMP/browsertype" "$BROWSERTYPE_BIN" || die "moving browsertype into $BROWSERTYPE_BIN failed"
  mv -- "$CHECKER_TMP/loadgen" "$LOADGEN" || die "moving loadgen into $LOADGEN failed"
  if [ "$CMD" = all ] && [ -z "${OPT[manifest]:-}" ]; then
    REPLAY_MANIFEST=$RUN_DIR/tmp/replay-default.json
    mv -- "$CHECKER_TMP/replay-default.json" "$REPLAY_MANIFEST" || die "moving loadgen's replay manifest into $RUN_DIR/tmp failed"
  fi
  checker_tmp_remove
  local oidc_issuer=http://${P}oidc-issuer.$NS.svc:8080
  local tier
  tier=$(pg_tier "$pg_cpu" "${pg_memory%Gi}")
  tier=$(jq -c --arg v "$pg_volume" --arg lv "$pg_log_volume" --arg c "$pg_class" --arg m "${UP_CLAIM_MULTIPLE:-}" \
    '. + {volume: $v, log_volume: $lv, compute_class: (if $c == "" then null else $c end), claim_multiple: (if $m == "" then null else ($m | tonumber) end)}' <<<"$tier")
  (umask 077 && jq -n --arg ns "$NS" --arg run "$RUN" --arg sc "$sc" --arg commit "$commit" --arg major "$major" \
    --arg issuer "$oidc_issuer" \
    --argjson stored_order "$STORED_ORDER_STATE" \
    --arg repo "$PRODUCTION_REPO" --arg incluster "$IN_CLUSTER" --arg created "$(utc_now)" --arg holder "$HOLDER_POD" --arg pidns "$(pid_ns)" \
    --arg session "$RUN_SESSION" --arg billing_key "$RUN_BILLING_LABEL_KEY" --arg dispatch_memory "$dispatch_memory" --arg database "$DATABASE" \
    --arg layout "$LAYOUT" --argjson deployments "$LAYOUT_DEPLOYMENTS" --argjson grace "$grace" --argjson prestop "$prestop" \
    --arg no_migrate_job "${OPT[no-migrate-job]:-}" --arg seed_image "${OPT[seed-image]:-}" --arg bus_allow_batched "${OPT[bus-allow-batched]:-}" \
    --argjson dispatch_env "$DISPATCH_ENV_JSON" --argjson migrate_deadline "${OPT[migrate-deadline]:-$MIGRATE_DEADLINE_SECONDS}" \
    --arg outbox_lane_window "$lane_window" --argjson unindexed "${OPT[unindexed-documents]:-null}" \
    --arg csh "${CS_HOST:-}" --arg csp "${CS_PORT:-}" --arg csi "${CS_INSTANCE:-}" --arg csl "${CS_LOGIN_SECRET:-}" \
    --arg csa "${CS_PROD_ADDRESS:-}" --arg csx "${CS_INSTANCE_PREFIX:-}" \
    --arg dispatch "$dispatch_image" --arg listener "$listener_image" --arg listener_ref "$listener_ref" --arg loadgen "$LOADTEST_IMAGE" --arg log_run "$LOADTEST_LOG_RUN" \
    --arg pg "$pg_image" --arg pg_ext "$PG_EXTENSIONS_IMAGE" --arg socat "$socat_image" --arg runner "$runner_image" --argjson nats "$nats_images" \
    --argjson listener_sizes "$listener_sizes" --argjson tier "$tier" --rawfile pgpw <(random_hex 24) --rawfile dt <(random_hex 32) --rawfile lt <(random_hex 32) \
    --argjson chat_answers "$chat_answers" --arg stub_merge_window "$merge_window_answer" --rawfile ct <(random_hex 32) \
    --argjson identity_answer "$identity_answer" --rawfile sic <(random_hex 32) \
    --argjson broker_answer "$broker_answer" --rawfile bt <(random_hex 32) \
    --rawfile sk <(random_hex 32) --rawfile pvk <(head -c 32 /dev/urandom | base64 -w0 | tr '+/' '-_' | tr -d '=') \
    '{namespace: $ns, run: $run, storage_class: $sc, dispatch_commit: $commit, oidc_issuer: $issuer,
      pg_major: $major, production_repo: (if $repo == "" then null else $repo end), in_cluster: ($incluster != ""), created: $created, holder_pod: $holder, pid_ns: $pidns,
      session: (if $session == "" then null else $session end),
      billing_label_key: (if $billing_key == "" then null else $billing_key end), database: $database,
      cloudsql: (if $database == "cloudsql" then {host: $csh, port: $csp, instance: $csi, login_secret: $csl,
        prod_address: $csa, instance_prefix: $csx} else null end),
      log_run: $log_run, images: ({dispatch: $dispatch, loadgen: $loadgen, listener: $listener, postgres: $pg, postgres_extensions: $pg_ext, socat: $socat, runner: $runner} + $nats),
      image_sources: {listener: $listener_ref}, postgres: $tier, dispatch_memory: $dispatch_memory, stored_order: $stored_order, browsertype: null,
      layout: $layout, deployments: $deployments, dispatch_env: $dispatch_env, grace_seconds: $grace, prestop_seconds: $prestop,
      migrate_job: ($no_migrate_job == ""), migrate_deadline_seconds: $migrate_deadline, migrate_step: null, seed_image: (if $seed_image == "" then null else $seed_image end),
      bus_allow_batched: ($bus_allow_batched != ""), outbox_lane_window: (if $outbox_lane_window == "" then null else ($outbox_lane_window | tonumber) end),
      unindexed_documents: $unindexed,
      stub_chat: $chat_answers.chat, stub_model_gateway: $chat_answers.model_gateway, stub_broker: $broker_answer,
      stub_merge_window: (if $stub_merge_window == "" then null else ($stub_merge_window | fromjson) end),
      stub_identity: $identity_answer,
      secrets: {pg_password: $pgpw, dispatch_token: $dt, listener_token: $lt, signing_key: $sk, push_vapid_key: $pvk, stub_chat_token: $ct, stub_broker_token: $bt,
        sign_in_client_secret: $sic}} + $listener_sizes' >"$STATE")
  chmod 600 "$STATE"
  # shellcheck disable=SC2016 # $c, $b, $d, $n, $rc, $rm, $rk, $l and $sp are jq's variables
  state_set '.runner = {cpu: $rc, memory: $rm, compute_class: (if $rk == "" then null else $rk end)} | .listeners = $l | .hub_claim_gi = $c | .hub_claim_bytes = (if $b == "" then null else ($b | tonumber) end) | .runner_deadline_seconds = $d | .named_days = $n | .sql_proxy = $sp' \
    --argjson l "$LISTENERS_JSON" --argjson sp "$SQL_PROXY" \
    --arg rc "$runner_cpu" --arg rm "$runner_memory" --arg rk "$runner_class" --argjson c "$HUB_CLAIM_GI" --arg b "$HUB_CLAIM_BYTES" --argjson d "$(job_pod_deadline "$RUNNER_DEADLINE_SECONDS")" --argjson n "$named_days"
  if [ -n "${OPT[mix]:-}" ] && mix_needs_access_accounts "${OPT[mix]}"; then state_set '.access_accounts = true'; fi
  run_samples_put
  if [ -n "$GITHUB_FAKE_LATENCY" ]; then
    # shellcheck disable=SC2016 # $l, $i, $c, $k and $w are jq's variables
    state_set '.github_fake = {latency: $l, image: $i, client_id: $c, cancel_client_id: $cc, repos: null} | .secrets.github_app_pem_b64 = $k | .secrets.cancel_app_pem_b64 = $ck | .secrets.github_webhook_secret = $w' \
      --arg l "$GITHUB_FAKE_LATENCY" --arg i "$GITHUB_FAKE_IMAGE" --arg c "Iv1.$(random_hex 8)" --arg cc "Iv1.$(random_hex 8)" \
      --rawfile k <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0) \
      --rawfile ck <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0) --rawfile w <(random_hex 32)
    [ "$(state '.secrets.github_app_pem_b64 | length')" -gt 100 ] && [ "$(state '.secrets.cancel_app_pem_b64 | length')" -gt 100 ] ||
      die "up: openssl genpkey made no App key for the GitHub fake"
    if [ -n "$GITHUB_FAKE_GRAPHQL_COSTS" ]; then
      install -m 600 -- "$GITHUB_FAKE_GRAPHQL_COSTS" "$RUN_DIR/tmp/github-fake-graphql-costs.json" ||
        die "up: copying --github-fake-graphql-costs into $RUN_DIR/tmp failed"
      # shellcheck disable=SC2016
      state_set '.github_fake.graphql_costs = {sha256: $s}' --arg s "$(sha256_of "$RUN_DIR/tmp/github-fake-graphql-costs.json")"
    fi
  fi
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

  local fixturebuckets_src=${LOADTEST_CLUSTER_FIXTUREBUCKETS:-}
  [ -z "$IN_CLUSTER" ] || fixturebuckets_src=${fixturebuckets_src:-$INCLUSTER_FIXTUREBUCKETS}
  if [ -n "$fixturebuckets_src" ]; then
    install -m 755 -- "$fixturebuckets_src" "$FIXTUREBUCKETS" ||
      die "up: copying the prebuilt fixturebuckets $fixturebuckets_src failed"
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

  # shellcheck disable=SC2016 # $n is jq's variable
  [ -z "${OPT[from-snapshot]:-}" ] || state_set '.from_snapshot = $n' --arg n "${OPT[from-snapshot]}"
  SOURCE_DATA=${OPT[from-snapshot]:+1}
  note "installing the copy in $NS"
  apply_manifest secrets.yaml.tmpl
  migrate_probe_start "$dispatch_image"
  [ "$DATABASE" = cloudsql ] || apply_manifest postgres.yaml
  apply_manifest oidc-issuer.yaml
  bus_apply
  migrate_probe_result "$dispatch_image"
  # shellcheck disable=SC2016 # $s and $t are jq's variables
  state_set '.migrate_step = $s | .settings_table = $t' --argjson s "$MIGRATE_CARRIES" --argjson t "$PROBE_SETTINGS"
  [ "$LAYOUT" != split ] || layout_settings_check "$dispatch_image"
  production_env_place "$dispatch_image"
  sign_in_issuer_place
  file_store_place
  apply_dispatch
  apply_runner
  if [ "$DATABASE" = cloudsql ]; then hub_claims_wait 0 0; else hub_claims_wait "${pg_volume%Gi}" "${pg_log_volume%Gi}"; fi
  [ "$DATABASE" = cloudsql ] || kube_for $((POD_WAIT_SECONDS + 60)) rollout status "statefulset/${P}postgres" --timeout="${POD_WAIT_SECONDS}s" >/dev/null || die "Postgres was not ready within $((POD_WAIT_SECONDS / 60)) min"
  bus_ready
  kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/${P}nats-box" --timeout="${POD_WAIT_SECONDS}s" >/dev/null || die "nats-box was not ready within $((POD_WAIT_SECONDS / 60)) min"
  kube_for $((POD_WAIT_SECONDS + 60)) wait --for=jsonpath='{.status.ready}'=1 "job/${P}runner" --timeout="${POD_WAIT_SECONDS}s" >/dev/null || die "the runner Job's pod was not ready within $((POD_WAIT_SECONDS / 60)) min"
  resolve_runner_pod
  kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/${P}oidc-issuer" --timeout="${POD_WAIT_SECONDS}s" >/dev/null ||
    die "the copy's token issuer (deployment ${P}oidc-issuer) was not ready within $((POD_WAIT_SECONDS / 60)) min, and without it dispatch-listener takes no send's role mark from Dispatch (an older listener exits, a newer one answers Dispatch's token 503)"
  put_loadgen
  stub_chat_start
  stub_identity_start
  stub_broker_start
  stub_file_store_start
  stub_legion_tokens_apply
  if [ "$DATABASE" = cloudsql ]; then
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
    pg_as_production
    if [ -n "${OPT[from-snapshot]:-}" ]; then
      snapshot_adopt
    else
      start_copy
      check_dispatch_identity
    fi
    [ -n "$IN_CLUSTER" ] || put_executable "$STORED_ORDER_BIN" /work/envoy-dispatch
    [ -z "$bt_commit" ] || put_executable "$BROWSERTYPE_BIN" /work/browsertype
    save_pg_settings "$RUN_DIR/postgres-settings.txt"
    psql_at postgres 'select version()' >"$RUN_DIR/postgres-version.txt" || die "select version() failed"
    start_daemon sampler
    note "the copy is up: run $RUN, $(<"$RUN_DIR/postgres-version.txt")"
  fi
  print_resources
}

nats_manifest_images() {
  local given=$1 nats reloader box ref
  nats=$(grep -oE 'image: [^ ]+/library/nats@sha256:[0-9a-f]{64}' "$MANIFESTS/nats.yaml" | head -n1)
  reloader=$(grep -oE 'image: [^ ]+/nats-server-config-reloader@sha256:[0-9a-f]{64}' "$MANIFESTS/nats.yaml" | head -n1)
  box=$(grep -oE 'image: [^ ]+/nats-box@sha256:[0-9a-f]{64}' "$MANIFESTS/nats.yaml" | head -n1)
  for ref in "$nats" "$reloader" "$box"; do
    [ -n "$ref" ] || {
      note "manifests/nats.yaml lacks one of its three images by digest (render-nats.sh writes them)"
      return 1
    }
    [ "$ref" = "$nats" ] && [ -n "$given" ] || resolve_image "${ref#image: }" >/dev/null || return 1
  done
  jq -n --arg n "${given:-${nats#image: }}" --arg r "${reloader#image: }" --arg b "${box#image: }" '{nats: $n, nats_reloader: $r, nats_box: $b}'
}

print_resources() {
  local jp='{range .items[*]}{.metadata.name}{range .spec.containers[*]}{"\t"}{.name}{": requests "}{.resources.requests}{", limits "}{.resources.limits}{end}{"\n"}{end}'
  [ "$(state '.database // "incluster"')" = cloudsql ] ||
    printf '%s\tdata volume (claim %s on %s): %s\n' "${P}postgres-0" "${P}data-${P}postgres-0" "$(state .storage_class)" "$(state .postgres.volume)"
  state '"listener\trequests and limits: cpu \(.listener_cpu), memory \(.listener_memory); dispatch-listener: cpu \(.dispatch_listener_cpu), memory \(.dispatch_listener_memory); ComputeClass of listener: \(.listener_compute_class // "none")"'
  printf '$ kubectl -n %s get pod -l %s=%s -o jsonpath='"'"'%s'"'"'\n' "$NS" "$RUN_LABEL" "$RUN" "$jp"
  kube get pod -l "$RUN_LABEL=$RUN" -o jsonpath="$jp" || die "kubectl could not read the copy's pods"
}

cmd_seed() {
  parse "namespace run embed-sample embed-no-record embed-query-delays stub-embed-latency stub-embed-documents-latency" "" "$@"
  positional 0 "no positional arguments"
  [ -z "${OPT[embed-sample]:-}${OPT[embed-no-record]:-}${OPT[embed-query-delays]:-}${OPT[stub-embed-latency]:-}${OPT[stub-embed-documents-latency]:-}" ] ||
    stub_embed_check_opts seed
  use_run
  exit_on_signal
  seed_run
}

seed_run() {
  [ ! -f "$RUN_DIR/seed.json" ] || die "run $RUN is seeded already ($RUN_DIR/seed.json)"
  ! db_exists dispatch_seed || die "the copy's Postgres already holds the template database dispatch_seed"
  [ -n "$IN_CLUSTER" ] || commit_migration_versions "$REPO_DIR" "$(state .dispatch_commit)" >/dev/null
  if [ "$(state '.database // "incluster"')" != cloudsql ]; then
    made_up_data || die "seed: run $RUN's database holds data that this run did not make up, so no seed was written; seed a new run"
    state_set '.made_up_template = "dispatch_seed"'
  fi
  ensure_daemons
  local started t0 rc drain_args=() finish_wait=4200
  started=$(utc_now) t0=$EPOCHREALTIME
  pg_log_start "$RUN_DIR/stage-logs/postgres-seed.log"
  wait_dispatch_healthy
  put_loadgen
  if [ -n "${OPT[stub-embed-documents-latency]:-}" ]; then
    stub_embed_up seed seed
    drain_args=(-embed-drain "${SEED_EMBED_DRAIN_SECONDS}s") finish_wait=$((4200 + SEED_EMBED_DRAIN_SECONDS))
  else
    note "seed: no stub embedder's flags, so no embedder runs and the template keeps each seeded text pending in its embedding queue"
  fi
  endpoints seed
  note "seeding through Dispatch's Service from the runner (the harness's 4 projects: 1,000 open and 250 closed issues of 8 comments each, each closed one with status done, and on one issue in four a plan document, Verification checks with results, open questions and threads)"
  runner_start -c "$JOB_SECRETS" seed /work/loadgen seed -allow-foreign "${ENDPOINTS[@]}" -out /work/seed.json
  rc=$(runner_wait seed 5400)
  [ "$rc" = 0 ] || die "loadgen seed ended with $rc; see $RUN_DIR/logs/seed.log"
  note "writing the production-shaped references through Dispatch's Service from the runner"
  endpoints seed-refs
  runner_start -c "$JOB_SECRETS" seed-refs /work/loadgen seed-refs -allow-foreign "${ENDPOINTS[@]}" -seed /work/seed.json
  rc=$(runner_wait seed-refs 5400)
  [ "$rc" = 0 ] || die "loadgen seed-refs ended with $rc; see $RUN_DIR/logs/seed-refs.log"
  endpoints seed-finish
  runner_start -c "$JOB_SECRETS" seed-finish /work/loadgen seed-finish -pg-file "$JOB_SECRETS/pg-url" -timeout 30m ${drain_args[@]+"${drain_args[@]}"}
  rc=$(runner_wait seed-finish "$finish_wait")
  [ "$rc" = 0 ] || die "loadgen seed-finish ended with $rc: $(tail -n 1 "$RUN_DIR/logs/seed-finish.log" 2>/dev/null) (see $RUN_DIR/logs/seed-finish.log)"
  pg_stage_log seed "$started"
  kube_read exec "$RUNNER_POD" -c runner -- cat /work/seed.json >"$RUN_DIR/seed.json.tmp" || die "copying seed.json back failed"
  mv -- "$RUN_DIR/seed.json.tmp" "$RUN_DIR/seed.json"
  local migration counts
  migration=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the seed's migration failed"
  counts=$(psql_at dispatch "$SEED_COUNTS_SQL") || die "counting the seed failed"
  stop_copy
  psql_write dispatch 'create extension if not exists pg_stat_statements' >/dev/null || die "create extension pg_stat_statements failed"
  psql_write postgres 'alter database dispatch rename to dispatch_seed' >/dev/null || die "renaming dispatch to dispatch_seed failed"
  jq -n --argjson migration "$migration" --arg at "$started" --argjson seconds "$(elapsed_since "$t0")" --argjson counts "$counts" \
    --argjson build "$(jq -c '{commit: (if .seed_image != null and .seed_image == .images.dispatch then null else .dispatch_commit end), image: .images.dispatch}' "$STATE")" \
    '{migration: $migration, build_commit: $build.commit, build_image: $build.image, created_at: $at, seed_seconds: $seconds, counts: $counts}' >"$RUN_DIR/seed.meta.json"
  note "seed done: template database dispatch_seed; $(jq -c . "$RUN_DIR/seed.meta.json")"
}

cmd_step() {
  parse "namespace run duration schedule typing-peers typing-rate typing-docs open-docs migrate-deadline" "reads-only typing" "$@"
  positional 2 "NAME FACTOR"
  use_run
  typing_parse
  open_docs_parse || return 1
  local reads=false
  [ -z "${OPT[reads-only]:-}" ] || reads=true
  [ -z "${OPT[schedule]:-}" ] || [ -z "${OPT[duration]:-}" ] ||
    die "step: --schedule sets the window, so give it without --duration"
  run_step "${POS[0]}" "${POS[1]}" "${OPT[duration]:-10m}" "$reads" steps "${OPT[schedule]:-}"
}

cmd_series() {
  parse "namespace run duration migrate-deadline" "" "$@"
  positional 0 "no positional arguments"
  use_run
  local d=${OPT[duration]:-10m}
  valid duration "$d" || die "--duration '$d' is not a whole number of s, m or h"
  run_series "$d"
  refine_run "$d"
}

cmd_soak() {
  parse "namespace run duration migrate-deadline" "" "$@"
  positional 0 "no positional arguments"
  use_run
  run_step 10x-hour 10 "${OPT[duration]:-60m}" false soak
}

cmd_db_size() {
  parse "namespace run pg-compute-class" "" "$@"
  local class=${OPT[pg-compute-class]:-}
  positional 2 "CPU MEMORY (for example 4 15Gi)"
  valid cpu "${POS[0]}" || die "db-size: CPU '${POS[0]}' is not a whole number of cores"
  valid memory "${POS[1]}" || die "db-size: MEMORY '${POS[1]}' is not a whole number of Gi (for example 15Gi)"
  [ -z "${OPT[pg-compute-class]+set}" ] || valid label_value "$class" ||
    die "db-size: --pg-compute-class '$class' is not a ComputeClass name, or none (default: the run's own)"
  use_run
  require_own_issuer
  run_billing_label_key >/dev/null || return 1
  ensure_daemons
  resize_postgres "${POS[0]}" "${POS[1]%Gi}" "$class"
}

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
  parse "namespace run dispatch-commit migrate-deadline public-projects" "" "$@"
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
    template_guard dispatch_seed "$commit"
  fi
  ensure_daemons
  local reset=false
  production_copy_check redeploy
  ! made_up_data || ! "$has_seed" || reset=true
  redeploy_apply "$commit" "$image"
  install_checker redeploy "$commit" "each step's"
  if "$reset"; then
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
  local d=$ROLL_HOLDS
  [ -n "$d" ] || return 0
  ROLL_HOLDS=""
  workload_patch deployment "$d" '{"spec":{"minReadySeconds":null}}' || {
    note "kubectl could not clear minReadySeconds on deployment $d. Later starts still require $ROLL_HOLD_SECONDS s more."
    return 1
  }
}

roll_at_exit() {
  roll_hold_clear || true
  roll_watch_stop
}

# A patch owns each field that it adds, so a later apply of dispatch.yaml could not take such a
# setting away again from a build that refuses it.
roll_settings_same() {
  local image=$1 new old ready=/healthz step=""
  ! "$MIGRATE_CARRIES" || ready=/readyz step=on
  new=$(printf '%s\n' "READY_PATH=$ready" "DISPATCH_MIGRATE_STEP=$step" "${PROBE_VALUES[@]}" | sort)
  old=$(manifest_values) || die "reading state.json's values for the running build failed"
  old=$(grep -E '^(READY_PATH|DISPATCH_(MIGRATE_STEP|ACCESS_ACCOUNTS|VERSION_PASS))=' <<<"$old" | sort)
  [ "$new" = "$old" ] ||
    die "roll: $image takes ${new//$'\n'/, }, and the running build takes ${old//$'\n'/, }, which a patch of its image does not change; nothing was changed. cluster.sh rollout renders the servers anew"
}

cmd_roll() {
  parse "namespace run dispatch-commit migrate-deadline public-projects" "" "$@"
  positional 0 "no positional arguments"
  local commit=${OPT[dispatch-commit]:-} image at patch rc=0 old events errs watched deadline unseen order i d n was recorded=""
  [ -n "$commit" ] || die "roll: --dispatch-commit is required"
  valid commit "$commit" || die "roll: --dispatch-commit '$commit' is not a full 40-hex commit sha"
  use_run
  require_own_issuer
  prebuilt_valid LOADTEST_CLUSTER_CHECKER roll
  image=$(image_for_commit "$commit")
  ensure_daemons
  production_copy_check roll
  lock_root "$RUN_DIR"
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  roll_settings_same "$image"
  if "$MIGRATE_CARRIES"; then
    if state_is '.migrate_job != false'; then
      migrate_job_run "${P}dispatch" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on "${PROBE_VALUES[@]}" ||
        die "roll: $MIGRATE_ERROR; nothing was rolled"
    else
      migrate_job_skipped dispatch "the servers of $commit" "$commit" || die "roll: $MIGRATE_ERROR; nothing was rolled"
    fi
  fi
  at=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  mkdir -p -- "$RUN_DIR/rolls"
  old=$RUN_DIR/tmp/roll.tsv events=$RUN_DIR/rolls/$at.tsv errs=$RUN_DIR/tmp/roll.err
  container_snapshot "$old"
  copy_is_ours "the Dispatch deployments" ||
    die "refusing to roll Dispatch in $NS: the lock does not give this run the copy (above)"
  : >"$events"
  trap roll_at_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  exec {watched}< <(exec timeout $((ROLL_SECONDS * $(dispatch_count) + 1500)) kubectl -n "$NS" get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL in (dispatch,dispatch-listener)" \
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
  patch=$(jq -c --arg image "$image" --arg at "$at" --argjson hold "$ROLL_HOLD_SECONDS" '{spec: {minReadySeconds: $hold, template: {
    metadata: {annotations: {"kubectl.kubernetes.io/restartedAt": $at}},
    spec: ({containers: [{name: "envoy-dispatch", image: $image}]}
      + if .stub_embed then {initContainers: [{name: "embedder-host", image: $image}]} else {} end)}}}' "$STATE") ||
    die "roll: writing the patch to $image from state.json failed"
  order=$(dispatch_roll_order) || die "roll: reading the order of the run's Dispatch Deployments from state.json failed"
  was=$(state .images.dispatch)
  for i in $order; do
    # shellcheck disable=SC2016 # $i is jq's variable
    d=$(deployments_jq 'deployments[$i] | "\(.name) \(.replicas)"' --argjson i "$i") ||
      die "reading the name and replicas of the run's Dispatch Deployment $i from state.json failed"
    n=${d#* } d=${d% *}
    ROLL_HOLDS=$d
    copy_server_change dispatch "" "$n" workload_patch deployment "$d" "$patch" || die "kubectl could not patch deployment $d to $image, so it runs what it ran; state.json names $(state .images.dispatch)"
    copy_is_ours "deployment $d" || die "refusing to record Dispatch's image after losing the copy's lock"
    if [ -z "$recorded" ]; then
      recorded=1
      # shellcheck disable=SC2016 # $c, $i and $t are jq's variables
      state_set '.dispatch_commit = $c | .images.dispatch = $i | .settings_table = $t' \
        --arg c "$commit" --arg i "$image" --argjson t "$PROBE_SETTINGS"
      install_checker roll "$commit" "each step's"
    fi
    note "deployment $d rolls to $image (commit $commit), one pod at a time, each new pod ready for $ROLL_HOLD_SECONDS s before an old one stops"
    kube_for $((ROLL_SECONDS + 60)) rollout status "deployment/$d" --timeout="${ROLL_SECONDS}s" >/dev/null || rc=$?
    roll_hold_clear || rc=1
    ((rc == 0)) ||
      die "deployment $d did not complete its roll and cleanup. See kubectl -n $NS describe deployment $d. The database is kept."
  done
  wait_dispatch_healthy
  # Last, since dispatch-listener is not ready without NATS, which open-docs --nats-down may have
  # stopped until wait_dispatch_healthy read it back.
  [ "$was" = "$image" ] || dispatch_listener_roll
  deadline=$((EPOCHSECONDS + ROLL_REMOVAL_SECONDS))
  while unseen=$(roll_unseen DELETED "$old" "$events") && [ -n "$unseen" ] && ((EPOCHSECONDS < deadline)); do
    sleep 1
  done
  roll_watch_stop
  [ -z "$unseen" ] ||
    die "roll: Dispatch runs commit $commit, but the watch did not see the removal of $(tr '\n' ' ' <<<"$unseen")within $ROLL_REMOVAL_SECONDS s, so a step in this roll fails its crash check: $(tr '\n' ' ' <"$errs")"
  note "the roll is done: $(dispatch_servers) Dispatch pods run commit $commit on the same database"
}


redeploy_apply() {
  local commit=$1 image=$2
  dispatch_stop
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  # shellcheck disable=SC2016 # $c, $i, $s, $t and $l are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i | .migrate_step = $s | .settings_table = $t
    | .file_search_in_build = ($l | split("\n") | any(. == "DISPATCH_FILE_SEARCH"))' \
    --arg c "$commit" --arg i "$image" --argjson s "$MIGRATE_CARRIES" --argjson t "$PROBE_SETTINGS" --arg l "$BUILD_SETTINGS"
  apply_dispatch
  apply_manifest dispatch-listener.yaml
  note "Dispatch and dispatch-listener now run $image (commit $commit)"
}

cmd_rollout() {
  parse "namespace run to-commit to-image migrate-deadline public-projects" "" "$@"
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
  production_copy_check rollout
  dispatch_rollout "$commit" "$image" "$RUN_DIR/rollout-$commit.json" || die "rollout: $MIGRATE_ERROR; nothing was rolled"
  note "Dispatch rolled to $image (commit $commit), keeping its replicas and the clone's database (RollingUpdate maxSurge 1 maxUnavailable 0); the roll's record is $RUN_DIR/rollout-$commit.json"
  install_checker rollout "$commit" "a later"
}

mix_schema() { jq -r '.schema // "none"' "$1" 2>/dev/null || echo none; }

mix_hour() {
  local hour
  hour=$(jq -er '.agents.hour | strings' "$1" 2>/dev/null) && date -u -d "$hour" +%H 2>/dev/null
}

mix_registers_fewer() { jq -e '.schema == 2 and .agents.registered < .agents.target' "$1" >/dev/null 2>&1; }

mix_holds() {
  # shellcheck disable=SC2016 # $re is jq's variable
  jq -e --arg re "$2" 'any(.routes[]?; .method == "GET" and (.route | test($re)))' "$1" >/dev/null
}

mix_needs_access_accounts() { mix_holds "$1" '^/api/v[12]/(projects/\{key\}/membership|access/person)$'; }

access_accounts_give() {
  local name=$1 mix=$2 lacks order i
  mix_needs_access_accounts "$mix" || return 0
  lacks=$(settings_lacking DISPATCH_ACCESS_ACCOUNTS) || die "replay-mix $name: reading the run's settings table from state.json failed"
  if [ -n "$lacks" ]; then
    note "replay-mix $name: the image $(state .images.dispatch) lists no $lacks in its settings table, so it answers the mix's membership and access routes with a refusal"
    return 0
  fi
  ! state_is '.access_accounts // false' || return 0
  state_set '.access_accounts = true'
  [ -n "$(state '.stub_embed_job // empty')" ] || return 0
  order=$(dispatch_roll_order) || die "replay-mix $name: reading the order of the run's Dispatch Deployments from state.json failed"
  for i in $order; do dispatch_roll "$i"; done
}

forward_merge_needed() {
  local cmd=$1 mix=$2 fake=$3 whose=$4
  [ -z "$fake" ] && mix_holds "$mix" '^/api/v2/repositories/\{owner\}/\{repo\}/forward-merge$' || return 0
  die "$cmd: --mix '$mix' holds GET /api/v2/repositories/{owner}/{repo}/forward-merge, which reads the branch from GitHub's stand-in and asks the merge window's, and $whose names no --github-fake; nothing was started"
}

mix_step_name() {
  local base=${1##*/}
  base=${base//[^A-Za-z0-9._-]/-}
  [[ $base == mix-* ]] || base=mix-$base
  printf '%s\n' "${base%.json}.json"
}

mix_change_one_project() {
  local form='^add (POST /api/v1/issues|PATCH /api/v1/issues/\{key\}) like [A-Z]+ /[A-Za-z0-9_{}/.-]+( (callers=[a-z-]+|one-project(=[^ ]+)?|(share|per-hour)=[0-9.eE+-]+))+$'
  [[ $1 =~ $form && $1 == *" one-project"* && $1 == *" "@(share|per-hour)=* && ! ($1 == *" share="* && $1 == *" per-hour="*) ]]
}

mix_schema_check() {
  local cmd=$1 mix=${OPT[mix]} schema multiple hour want given="" flag
  schema=$(mix_schema "$mix")
  case $schema in
    1)
      for flag in share phase-mix; do
        [ -z "${OPT[$flag]+set}" ] ||
          die "$cmd: --$flag '${OPT[$flag]}' is for a load by agents (schema 2), and --mix '$mix' is a day's capture (schema 1)"
      done
      return 0
      ;;
    2) ;;
    *) die "$cmd: --mix '$mix' has schema $schema, not 1 (a day's capture) or 2 (a load by agents)" ;;
  esac
  multiple=$(jq -er '.agents.multiple | numbers' "$mix" 2>/dev/null) && hour=$(mix_hour "$mix") ||
    die "$cmd: --mix '$mix' has schema 2, a load by agents, and names no agents.multiple or no agents.hour"
  for flag in rate-multiple session-multiple; do
    awk -v g="${OPT[$flag]}" -v w="$multiple" 'BEGIN { exit !(g + 0 == w + 0) }' ||
      die "$cmd: --$flag ${OPT[$flag]} is not the one multiple of the load by agents in --mix '$mix'; give --$flag $multiple"
  done
  [ -z "${OPT[registered-session-multiple]+set}" ] ||
    die "$cmd: --registered-session-multiple ${OPT[registered-session-multiple]} is not for the load by agents in --mix '$mix', which states how many sessions it registers; leave the flag out"
  [ "${OPT[mix-hour]}" = peak ] || [ "${OPT[mix-hour]}" = "$hour" ] ||
    die "$cmd: --mix-hour ${OPT[mix-hour]} is not the one hour of the load by agents in --mix '$mix'; give --mix-hour $hour or peak"
  want=$(jq -r '.agents.schedule_sha256 // ""' "$mix")
  [ -z "${OPT[schedule]:-}" ] || given=$(sha256_of "${OPT[schedule]}")
  [ -n "$want" ] || [ -z "$given" ] ||
    die "$cmd: --schedule '${OPT[schedule]}' is not for the load by agents in --mix '$mix', which is sent at its hour's mean rate; leave the flag out"
  [ "$given" = "$want" ] ||
    die "$cmd: --schedule '${OPT[schedule]:-}' has SHA-256 ${given:-none}, and the load by agents in --mix '$mix' is shaped by the schedule of SHA-256 ${want:-none}"
  [ -z "${OPT[share]+set}" ] || { positive_number "${OPT[share]}" && awk -v s="${OPT[share]}" 'BEGIN { exit !(s + 0 <= 1) }'; } ||
    die "$cmd: --share '${OPT[share]}' is not a number above 0 and at most 1"
}

# Writes a load file that run-job compressed out again, under the name and with the bytes it had, so that
# a run's records hold the SHA-256 of the file that its caller named.
load_file_unpack() {
  local flag=$1 file=$2 out
  [ -f "$file" ] || die "$CMD: --$flag '$file' is not a file"
  out=$CLUSTER_ROOT/load-files/$(sha256_of "$file") || exit 1
  (umask 077 && mkdir -p -- "$out") || die "$CMD: cannot create $out"
  out+=/${file##*/} out=${out%.gz}
  gzip -dc -- "$file" >"$out.part" && mv -- "$out.part" "$out" || die "$CMD: --$flag '$file' could not be uncompressed into $out"
  printf '%s\n' "$out"
}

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

replay_mix_check_opts() {
  local cmd=$1 mix=${OPT[mix]:-} rate=${OPT[rate-multiple]:-} sess=${OPT[session-multiple]:-}
  local hour=${OPT[mix-hour]:-} duration=${OPT[duration]:-} probe=${OPT[probe]:-}
  local schedule=${OPT[schedule]:-}
  local start_minute=${OPT[schedule-start-minute]-0} schedule_hour change warmup_max=$REPLAY_WARMUP_MAX_SECONDS
  [ "$cmd" != shape ] || warmup_max=$SHAPE_CACHE_WARMUP_SECONDS
  [[ ${OPT[pod-clocks]:-off} == on || ${OPT[pod-clocks]:-off} == off ]] ||
    die "$cmd: --pod-clocks is on or off"
  [ -n "$mix" ] || die "$cmd: --mix <file> is required: the saved mix of loadgen mix-fetch the run replays"
  [ -f "$mix" ] || die "$cmd: --mix '$mix' is not a file"
  [ -z "${OPT[mix-top-up]:-}" ] || [ -f "${OPT[mix-top-up]}" ] || die "$cmd: --mix-top-up '${OPT[mix-top-up]}' is not a file"
  [ -z "${OPT[mix-items]:-}" ] || [ -f "${OPT[mix-items]}" ] || die "$cmd: --mix-items '${OPT[mix-items]}' is not a file"
  [ -z "${OPT[agent-sessions]:-}" ] || [ -f "${OPT[agent-sessions]}" ] || die "$cmd: --agent-sessions '${OPT[agent-sessions]}' is not a file"
  [ -z "${OPT[search-profile]:-}" ] || [ -f "${OPT[search-profile]}" ] || die "$cmd: --search-profile '${OPT[search-profile]}' is not a file"
  [[ -z ${OPT[search-header]+set} || ${OPT[search-header]} =~ ^[^[:space:]=:]+=[^[:cntrl:]]+$ ]] ||
    die "$cmd: --search-header is not NAME=VALUE on one line, a request header's name and its value; what was given is not printed"
  [ -n "$rate" ] || die "$cmd: --rate-multiple <r> is required: every route of the mix at its rate of --mix-hour times r"
  positive_number "$rate" || die "$cmd: --rate-multiple '$rate' is not a number above 0"
  [ -n "$sess" ] || die "$cmd: --session-multiple <s> is required: the live sessions and sockets times s"
  positive_number "$sess" || die "$cmd: --session-multiple '$sess' is not a number above 0"
  [ -z "${OPT[registered-session-multiple]+set}" ] || positive_number "${OPT[registered-session-multiple]}" ||
    die "$cmd: --registered-session-multiple '${OPT[registered-session-multiple]}' is not a number above 0"
  awk -v g="${OPT[registered-session-multiple]:-0}" -v s="$sess" 'BEGIN { exit !(g + 0 <= s + 0) }' ||
    die "$cmd: --registered-session-multiple '${OPT[registered-session-multiple]}' is above --session-multiple '$sess', the sessions it registers some of"
  [ -n "$hour" ] || die "$cmd: --mix-hour <day|peak|HH> is required"
  [ "$hour" = day ] || [ "$hour" = peak ] || [[ $hour =~ ^([01][0-9]|2[0-3])$ ]] ||
    die "$cmd: --mix-hour '$hour' is not day, peak or a UTC hour (00 to 23)"
  [ -n "$duration" ] || die "$cmd: --duration <d> is required: the measured window"
  valid duration "$duration" || die "$cmd: --duration '$duration' is not a whole number of s, m or h"
  [ -z "${OPT[warmup]+set}" ] || { [[ ${OPT[warmup]} =~ ^[1-9][0-9]{0,3}[smh]$ ]] && (($(replay_warmup_seconds) <= warmup_max)); } ||
    die "$cmd: --warmup '${OPT[warmup]}' is not a whole number of s, m or h above 0 and at most $((warmup_max / 60))m: how long the load runs before the measured window"
  [ -z "${OPT[hot-set-relations]:-}" ] || [ -f "${OPT[hot-set-relations]}" ] ||
    die "$cmd: --hot-set-relations '${OPT[hot-set-relations]}' is not a file: one relation name a line, # for a comment, which loadgen pg-statements sizes at the window's start"
  [ -z "${OPT[embed-query-delays]:-}" ] || [ -f "${OPT[embed-query-delays]}" ] ||
    die "$cmd: --embed-query-delays '${OPT[embed-query-delays]}' is not a file: the stub embedder's delays by query, for loadgen stub-embed -query-delays"
  [ -z "${OPT[production-answers]:-}" ] || [ -f "${OPT[production-answers]}" ] ||
    die "$cmd: --production-answers '${OPT[production-answers]}' is not a file: production's median answer by route, for loadgen judge-input -production-answers"
  [ -z "${OPT[production-tables]:-}" ] || [ -f "${OPT[production-tables]}" ] ||
    die "$cmd: --production-tables '${OPT[production-tables]}' is not a file: the rows production wrote in each table, for loadgen judge-input -production-tables"
  if [ -n "${OPT[graph-kinds]:-}" ]; then
    [ -f "${OPT[graph-kinds]}" ] ||
      die "$cmd: --graph-kinds '${OPT[graph-kinds]}' is not a file: loadgen meaning-bounds -out's JSON record of each kind's key, column, predicate and bound"
  fi
  if [ "$cmd" != shape ]; then
    if ((${#GRAPH_BOUNDS[@]} > 0)) && [ -z "${OPT[graph-kinds]:-}" ]; then
      die "$cmd: --graph-bound requires --graph-kinds FILE: loadgen meaning-bounds -out's JSON record, whose key, column and predicate match each graph to its kind"
    fi
    if ((${#GRAPH_BOUNDS[@]} == 0)) && [ -n "${OPT[graph-kinds]:-}" ]; then
      die "$cmd: --graph-kinds belongs to --graph-bound, which is not given"
    fi
  fi
  if [ -n "${OPT[schedule]+set}" ]; then
    [ -f "$schedule" ] || die "$cmd: --schedule '$schedule' is not a file"
    schedule_hour=$(jq -er '
      select(.schema == 1 and (.counts | type == "array" and length == 60)
        and (.factors | type == "array" and length == 60) and (.total | type == "number" and . > 0))
      | .hour | strings | capture("^\\d{4}-\\d{2}-\\d{2}T(?<hour>[01][0-9]|2[0-3]):00:00Z$").hour
    ' "$schedule" 2>/dev/null) ||
      die "$cmd: --schedule '$schedule' needs schema 1, 60 counts, 60 factors, a total above 0 and a whole UTC hour"
    [[ $start_minute =~ ^([0-9]|[1-5][0-9])$ ]] ||
      die "$cmd: --schedule-start-minute '$start_minute' is not an integer from 0 to 59"
    ((start_minute * 60 + $(duration_seconds "$duration") <= 3600)) ||
      die "$cmd: --duration '$duration' from --schedule-start-minute $start_minute crosses the end of --schedule '$schedule' at source minute 60"
    [ "$hour" != day ] || die "$cmd: --mix-hour day cannot be used with --schedule '$schedule'"
    [ "$hour" = peak ] || [ "$hour" = "$schedule_hour" ] ||
      die "$cmd: --mix-hour $hour differs from --schedule '$schedule' hour $schedule_hour"
  elif [ -n "${OPT[schedule-start-minute]+set}" ]; then
    die "$cmd: --schedule-start-minute needs --schedule"
  fi
  [ -z "${OPT[plan]+set}" ] || [ -f "${OPT[plan]}" ] || die "$cmd: --plan '${OPT[plan]}' is not a file"
  mix_schema_check "$cmd"
  if [ -n "${OPT[production-peak]+set}" ]; then
    { [ -f "${OPT[production-peak]}" ] && [ -r "${OPT[production-peak]}" ]; } ||
      die "$cmd: --production-peak '${OPT[production-peak]}' is not a readable file"
    jq -e '.schema == 1 and (.busiest.per_second | type) == "number" and (.sessions.peak | type) == "number"' "${OPT[production-peak]}" >/dev/null 2>&1 ||
      die "$cmd: --production-peak '${OPT[production-peak]}' is not loadgen production-peak's file: schema 1 with busiest.per_second and sessions.peak"
  fi
  if [ -n "$probe" ]; then
    [ "$probe" = both ] || [ "$probe" = one ] ||
      die "$cmd: --probe must be both or one (the access probe)"
  fi
  for change in ${MIX_CHANGES[@]+"${MIX_CHANGES[@]}"}; do
    [[ $change =~ ^(move\ (0|1)(\.[0-9]+)?\ [A-Z]+\ /[A-Za-z0-9_{}/.-]+\ -\>\ |add\ )[A-Z]+\ /[A-Za-z0-9_{}/.=\&?-]+(\ like\ [A-Z]+\ /[A-Za-z0-9_{}/.-]+)?(\ callers=[a-z-]+)?(\ share=[0-9.]+)?$ ]] ||
      [[ $change =~ ^move\ (0|1)(\.[0-9]+)?\ GET\ /[A-Za-z0-9_{}/.-]+\ -\>\ GET\ /[A-Za-z0-9_{}/.=\&?-]+\ without=[a-z_]+(,[a-z_]+)*$ ]] ||
      [[ $change =~ ^redraw\ [A-Z]+\ /[A-Za-z0-9_{}/.-]+\ max-(bytes|issues)=[1-9][0-9]*$ ]] ||
      [[ $change =~ ^leave-out\ [A-Z]+\ /[A-Za-z0-9_{}/.-]+$ ]] ||
      mix_change_one_project "$change" ||
      die "$cmd: --mix-change '$change' is not 'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>|without=<field>[,<field>]]', 'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>', 'add POST /api/v1/issues|PATCH /api/v1/issues/{key} like <METHOD> <route> [callers=<kind>] one-project[=<KEY>] per-hour=<n>|share=<f>', 'leave-out <METHOD> <route>' or 'redraw <METHOD> <route> max-bytes=<n>|max-issues=<n>'"
  done
  if [ -n "${OPT[merges-per-day]:-}" ]; then
    positive_number "${OPT[merges-per-day]}" || die "$cmd: --merges-per-day '${OPT[merges-per-day]}' is not a number above 0"
  fi
  if [ -n "${OPT[merge-views]:-}" ]; then
    [ -n "${OPT[merges-per-day]:-}" ] || die "$cmd: --merge-views belongs to --merges-per-day: the views open while the merges are published"
    valid count "${OPT[merge-views]}" || die "$cmd: --merge-views '${OPT[merge-views]}' is not a whole number above 0"
  fi
  ci_lane_check_opts "$cmd"
  prewindow_check_opts "$cmd"
  if [ -n "${OPT[goroutine-interval]+set}" ]; then
    { valid duration "${OPT[goroutine-interval]}" && (($(duration_seconds "${OPT[goroutine-interval]}") >= 5)); } ||
      die "$cmd: --goroutine-interval '${OPT[goroutine-interval]}' is not a whole number of s, m or h of at least 5s"
  fi
  if [ -n "${OPT[tree-fill-wait]+set}" ]; then
    go_duration_seconds "${OPT[tree-fill-wait]}" >/dev/null ||
      die "$cmd: --tree-fill-wait '${OPT[tree-fill-wait]}' is not a Go duration of 0 or more (for example 90m or 2h30m): how long the run waits for the display tree fill before its window"
  fi
  stub_embed_check_opts "$cmd"
  db_readings_check "$cmd"
  named_day_check "$cmd" mix embed-sample webhook-rates
  [ -z "${OPT[phase-mix]:-}" ] || named_day_check "$cmd" phase-mix webhook-rates
}

db_readings_check() {
  local cmd=$1 v name edges limit file seconds size seen=" "
  for v in ${DB_READINGS[@]+"${DB_READINGS[@]}"}; do
    [[ $v =~ ^([^:=]*):([^:=]*):([^:=]*)=(.+)$ ]] || die "$cmd: --db-reading '$v' is not NAME:EDGES:LIMIT=FILE"
    name=${BASH_REMATCH[1]} edges=${BASH_REMATCH[2]} limit=${BASH_REMATCH[3]} file=${BASH_REMATCH[4]}
    [[ $name =~ ^[a-z0-9-]+$ ]] || die "$cmd: --db-reading '$v': the name '$name' is not of a-z, 0-9 and '-'"
    [[ $seen != *" $name "* ]] || die "$cmd: --db-reading names $name twice; give each reading a name of its own"
    seen+="$name "
    [ "$edges" = start ] || [ "$edges" = end ] || [ "$edges" = start,end ] ||
      die "$cmd: --db-reading '$v': the edges '$edges' are not start, end or start,end"
    { seconds=$(go_duration_seconds "$limit") && awk -v s="$seconds" 'BEGIN { exit !(s >= 0.001 && s <= 120) }'; } ||
      die "$cmd: --db-reading '$v': the limit '$limit' is not a Go duration from 1ms to 120s"
    { [ -f "$file" ] && [ -r "$file" ]; } || die "$cmd: --db-reading '$v': '$file' is not a readable file"
    size=$(wc -c <"$file") || die "$cmd: --db-reading '$v': reading '$file' failed"
    ((size <= 65536)) || die "$cmd: --db-reading '$v': '$file' is $size bytes, over 65536 (64 KiB)"
    grep -q '[^[:space:]]' "$file" || die "$cmd: --db-reading '$v': '$file' holds no statement"
  done
}

db_readings_seed_only() {
  ((${#DB_READINGS[@]} == 0)) ||
    die "$1: --db-reading puts up to 1000 rows of its statement's answer into the Job's log, and this run's database comes from a dump, whose text must stay out of that log; a run on the made-up seed takes it. Nothing was started"
}

db_readings_put() {
  local name=$1 v reading
  DB_READING_ARGS=()
  ((${#DB_READINGS[@]} > 0)) || return 0
  runner_exec mkdir -p "/work/steps/$name/db-readings" || die "replay-mix: mkdir /work/steps/$name/db-readings in the runner failed"
  for v in "${DB_READINGS[@]}"; do
    reading=/work/steps/$name/db-readings/${v%%:*}.sql
    runner_put "${v#*=}" "$reading"
    DB_READING_ARGS+=(-reading "${v%%=*}=$reading")
  done
}

db_readings_wait() {
  local name=$1 dir=$2 v limit seconds bound=60 rc
  ((${#DB_READINGS[@]} > 0)) || return 0
  for v in "${DB_READINGS[@]}"; do
    limit=${v%%=*}
    seconds=$(go_duration_seconds "${limit##*:}")
    bound=$((bound + 30 + $(awk -v s="$seconds" 'BEGIN { printf "%d", (s == int(s)) ? s : int(s) + 1 }')))
  done
  note "replay-mix $name: waiting up to $bound s for loadgen pg-statements to end, so its readings are in db-readings.json before job-files"
  if rc=$(runner_wait "pg-$name" "$bound" "$dir"); then
    [ "$rc" = 0 ] || note "replay-mix $name: loadgen pg-statements ended with exit $rc; the step keeps whatever db-readings.json it wrote"
  else
    note "replay-mix $name: no exit status of loadgen pg-statements was read; the step keeps whatever db-readings.json it wrote"
  fi
}

replay_mix_load_check() {
  local cmd=$1 loadgen=$2 copy=${3:-} out change checked="" args=()
  if [ -n "$REPLAY_MEAN_RATE" ]; then
    args=(-mean-rate)
    checked="--mix '${OPT[mix]}' at its hour's mean rate"
  elif [ -n "${OPT[schedule]:-}" ]; then
    args=(-schedule "${OPT[schedule]}" -schedule-start-minute "${OPT[schedule-start-minute]-0}")
    checked="--schedule '${OPT[schedule]}'"
  fi
  [ -n "$checked" ] || { [ -n "${OPT[plan]:-}${OPT[search-header]:-}" ] && [ -n "$copy" ]; } || return 0
  args+=(-duration "${OPT[duration]}" -mix "${OPT[mix]}" -mix-hour "${OPT[mix-hour]}")
  if [ -z "$copy" ]; then
    out=$("$loadgen" schedule-check "${args[@]}" 2>&1 >/dev/null) ||
      die "$cmd: loadgen schedule-check refused $checked; nothing was started: $out"
    return 0
  fi
  if [ -n "${OPT[plan]:-}" ]; then
    args+=(-plan "${OPT[plan]}")
    checked+="${checked:+ and }--plan '${OPT[plan]}'"
  fi
  if [ -n "${OPT[search-header]:-}" ]; then
    args+=(-search-header "${OPT[search-header]}")
    checked+="${checked:+ and }--search-header ${OPT[search-header]%%=*}"
  fi
  for change in ${MIX_CHANGES[@]+"${MIX_CHANGES[@]}"}; do args+=(-mix-change "$change"); done
  [ -z "${OPT[mix-top-up]:-}" ] || args+=(-mix-top-up "${OPT[mix-top-up]}")
  [ -z "${OPT[mix-items]:-}" ] || args+=(-mix-items "${OPT[mix-items]}")
  [ -z "${OPT[search-profile]:-}" ] || args+=(-search-profile "${OPT[search-profile]}")
  [ -z "${OPT[search-replace-missing]+set}" ] || args+=(-search-replace-missing)
  [ -z "${OPT[create-project]:-}" ] || args+=(-mix-create-project "${OPT[create-project]}")
  out=$("$loadgen" replay-plan -source mix "${args[@]}" -copy "$copy" \
    -rate-multiple "${OPT[rate-multiple]}" -session-multiple "${OPT[session-multiple]}" ${OPT[registered-session-multiple]:+-registered-session-multiple "${OPT[registered-session-multiple]}"} ${OPT[share]:+-share "${OPT[share]}"} 2>&1 >/dev/null) ||
    die "$cmd: loadgen replay-plan -source mix refused $checked with the copy's record $copy; nothing was started: $out"
}

private_projects_check() {
  local cmd=$1 given=${OPT[private-projects]:-}
  [ -n "$given" ] || die "$cmd: --private-projects none is required: the copy finds by itself the projects that the restored database marks private"
  [ "$given" = none ] ||
    die "$cmd: --private-projects takes none alone, and what was given is not printed. The copy finds by itself the projects that were private at the recovery point; for one that turned private later, delete the copy and take a newer recovery point"
}

# Refuses a copy that is known, before anything is created for it, to hold a project that production has closed.
# loadgen copy asks the copy's own database again. No message quotes the file: one made with another query could
# hold a private project's key.
public_projects_check() {
  local cmd=$1 file=$2 copy=${3:-} instance=${4:-} listed=${OPT[accept-private-projects]:-/dev/null} kept='[]' found
  if [ -n "$copy" ]; then
    ! jq -e '.source.kind == "seed"' "$copy" >/dev/null 2>&1 || return 0
    kept=$(jq -ec '[.project_spans[]?.project] - (.private_projects // []) - ["PROBEA", "PROBEB"]' "$copy" 2>/dev/null) || kept='[]'
  fi
  [ -n "$file" ] || die "$cmd: --public-projects FILE is required on production's data: the projects that are public in production, read with public-projects.sql in the last 24 hours, since production can have closed one of the copy's since its recovery point"
  [ -f "$file" ] || die "$cmd: --public-projects '$file' is not a file"
  # shellcheck disable=SC2016 # jq's variables
  found=$(jq -rn --argjson now "$(now)" --argjson kept "$kept" --slurpfile file "$file" --rawfile listed "$listed" '
    ($file | if length == 1 then .[0] else error("not one value") end) as $r
    | ($now - ($r.read_at | fromdateiso8601)) as $age
    | if ($r.public_projects | length) == 0 then error("no project")
      elif ($r.count != null and $r.count != ($r.public_projects | length))
        or ($r.created_at != null and ($r.created_at | keys) != ($r.public_projects | sort)) then error("not whole")
      elif $age < 0 or $age > 86400 then "old"
      else $kept - $r.public_projects - ($listed | split("\n")) | length end' 2>/dev/null) ||
    die "$cmd: --public-projects '$file' is not what public-projects.sql prints, names no project, or gives a count or created_at that its list does not fit; make it again"
  [ "$found" != old ] || die "$cmd: --public-projects '$file' was not read within the last 24 hours; make it again with public-projects.sql"
  [ "$found" = 0 ] ||
    die "$cmd: projects of the copy of the record '$copy' that are not public in production: $found; delete this copy and take a newer recovery point: $(copy_delete_command "$instance")"
}

copy_delete_command() {
  [ -n "$1" ] || {
    printf 'cluster.sh down --namespace %s --run %s' "$NS" "${RUN:-RUN}"
    return 0
  }
  local prefix=${OPT[instance-prefix]:-}
  [ -n "$prefix" ] || [ ! -f "${STATE:-}" ] || prefix=$(state '.cloudsql.instance_prefix // empty')
  local SCRATCH_PREFIX=${prefix:-PREFIX} SCRATCH_TOOL_CONFIGMAP=${SCRATCH_TOOL_CONFIGMAP:-CONFIGMAP} SCRATCH_TOOL_KEY=${SCRATCH_TOOL_KEY:-KEY} SCRATCH_SQL_IMAGE=${SCRATCH_SQL_IMAGE:-$SCRATCH_SQL_IMAGE_DEFAULT}
  scratch_delete_command "$1"
}

copy_delete_words() {
  local instance
  instance=${OPT[prepared]:-$(state '.cloudsql.instance // empty')} || die "$CMD: reading the run's instance from state.json failed"
  printf 'where the message asks for the copy to be deleted, that is: %s' "$(copy_delete_command "$instance")"
}

PUBLIC_PROJECTS_RUNNER=/work/public-projects.json PUBLIC_PROJECTS_FLAG="" ACCEPT_PRIVATE_POD=/work/accept-private-projects

accept_private_check() {
  local file=${OPT[accept-private-projects]:-} reason=${OPT[accept-private-reason]:-} amiss
  [ -n "${OPT[accept-private-projects]+set}${OPT[accept-private-reason]+set}" ] || return 0
  { [ -n "$file" ] && [[ $reason == *[![:space:]]* ]]; } || die "$CMD: --accept-private-projects FILE and --accept-private-reason TEXT are given together or not at all"
  [ -f "$file" ] || die "$CMD: --accept-private-projects names no file, and what it was given is not printed"
  # shellcheck disable=SC2016 # jq's variables
  amiss=$(jq -rn --rawfile list "$file" --arg reason "$reason" '
    ($list | rtrimstr("\n") | split("\n")) as $keys
    | [$reason | ascii_upcase | scan("[A-Z0-9]+")] as $words
    | if ($list | test("[^ \t\r\n]") | not) then "--accept-private-projects is an empty file: it holds a project key on each line"
      elif any($keys[]; test("^[A-Z][A-Z0-9]{1,9}$") | not) then "--accept-private-projects holds a line that is no project key, and it is not printed"
      elif ($keys | unique | length) < ($keys | length) then "--accept-private-projects holds a project key twice"
      elif ($reason | test("[\r\n]")) then "--accept-private-reason is one line of text that says why"
      elif any($keys[]; . as $key | ($reason | contains($key)) or any($words[]; . == $key)) then
        "--accept-private-reason holds a key of --accept-private-projects, which the log would then print: say why without it"
      else "" end' 2>/dev/null) || die "$CMD: --accept-private-projects could not be read"
  [ -z "$amiss" ] || die "$CMD: $amiss"
}

accept_private_flags() {
  local quote="'\\''"
  [ -z "${OPT[accept-private-projects]:-}" ] ||
    printf " -accept-private-projects %s -accept-private-reason '%s'" "$ACCEPT_PRIVATE_POD" "${OPT[accept-private-reason]//\'/$quote}"
}

accept_dump_flags() {
  local quote="'\\''"
  [ -z "${OPT[accept-dump]:-}" ] ||
    printf " -accept-dump %s -accept-dump-reason '%s'" "${OPT[accept-dump]}" "${OPT[accept-dump-reason]//\'/$quote}"
}

accept_private_restore_put() {
  local src
  [ -n "${OPT[accept-private-projects]:-}" ] || return 0
  src=$(cp_source "${OPT[accept-private-projects]}") && kube cp "$src" "$1:$ACCEPT_PRIVATE_POD" -c restore >/dev/null
}

# Puts the files into the runner at each check, so that a newer one at the same path counts.
public_projects_put() {
  PUBLIC_PROJECTS_FLAG=""
  [ -z "${OPT[public-projects]:-}" ] || {
    runner_put "${OPT[public-projects]}" "$PUBLIC_PROJECTS_RUNNER"
    PUBLIC_PROJECTS_FLAG="-public-projects $PUBLIC_PROJECTS_RUNNER "
  }
  [ -z "${OPT[accept-private-projects]:-}" ] || {
    runner_put "${OPT[accept-private-projects]}" "$ACCEPT_PRIVATE_POD"
    PUBLIC_PROJECTS_FLAG="${PUBLIC_PROJECTS_FLAG% }$(accept_private_flags) "
  }
}

copy_check_opts() {
  local cmd=$1 defaults=$2 multiple=${OPT[multiple]:-} flag v id='[A-Za-z_][A-Za-z0-9_]*' column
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
  private_projects_check "$cmd"
  COPY_TITLE_CHECK_ACCEPT=${OPT[title-check-accept]:-}
  column="$id\\.$id(\\.$id)?"
  column="^$column(,$column)*\$"
  [ -z "$COPY_TITLE_CHECK_ACCEPT" ] || [[ $COPY_TITLE_CHECK_ACCEPT =~ $column ]] ||
    die "$cmd: --title-check-accept '$COPY_TITLE_CHECK_ACCEPT' is not a comma-separated list of table.column or schema.table.column, the columns the copy's title check names; it takes no pattern such as '*'"
  valid image "${OPT[migrate-image]-ghcr.io/x@sha256:$(printf '0%.0s' {1..64})}" ||
    die "$cmd: --migrate-image '${OPT[migrate-image]}' is not an image reference with its sha256 digest"
  COPY_INDEX_ALLOWANCE=${OPT[index-allowance]:-}
  [ -z "$COPY_INDEX_ALLOWANCE" ] || valid duration "$COPY_INDEX_ALLOWANCE" ||
    die "$cmd: --index-allowance '$COPY_INDEX_ALLOWANCE' is not a duration such as 12h, 90m or 5400s: the time the multiply's work after its last replica may take together: its index builds, the display trees, search_items and the vacuum"
}

copy_migrate_image() {
  [ -n "${OPT[migrate-image]:-}" ] || return 0
  # shellcheck disable=SC2016 # $i is jq's variable
  state_set '.migrate_image = $i' --arg i "${OPT[migrate-image]}"
  note "migrate step: from now on a migrate Job of $(state .images.dispatch), which every server runs, that fails at its object reads' time limit, or whose last result nobody can read, is followed by one of ${OPT[migrate-image]} (--migrate-image)"
}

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

dump_check_opts() {
  local cmd=$1
  DUMP_BUCKET=${OPT[dump-bucket]:-} DUMP_CLAIM=${OPT[dump-claim]:-} DUMP_PREFIX=${OPT[dump-prefix]:-}
  DUMP_SA=${OPT[restore-service-account]:-$RESTORE_SERVICE_ACCOUNT_DEFAULT} DUMP_JOBS=${OPT[jobs]:-4}
  dump_place_check "$cmd" "$DUMP_BUCKET" "$DUMP_CLAIM" "the bucket the dump Job writes"
  [ -n "$DUMP_PREFIX" ] || die "$cmd: --dump-prefix dumps/<snapshot time>/ is required: the dump's prefix in the bucket"
  valid dump_prefix "$DUMP_PREFIX" || die "$cmd: --dump-prefix '$DUMP_PREFIX' is not a path of the bucket (for example dumps/2026-12-19T03:00:00Z/)"
  valid pod "$DUMP_SA" || die "$cmd: --restore-service-account '$DUMP_SA' is not a ServiceAccount name"
  [[ $DUMP_JOBS =~ ^[1-9][0-9]?$ ]] || die "$cmd: --jobs '$DUMP_JOBS' is not a whole number from 1 to 99: pg_restore's parallel jobs"
  accept_dump_check "$cmd"
  DUMP_KEY_SECRET=${OPT[dump-key-secret]:-} DUMP_MANIFEST_SHA256=${OPT[dump-manifest-sha256]:-}
  [ -n "$DUMP_KEY_SECRET$DUMP_MANIFEST_SHA256" ] || return 0
  [ -n "$DUMP_KEY_SECRET" ] && [ -n "$DUMP_MANIFEST_SHA256" ] ||
    die "$cmd: --dump-key-secret and --dump-manifest-sha256 go together: a sealed dump's key, and the SHA-256 of its manifest.json"
  [ -z "$DUMP_CLAIM" ] || die "$cmd: a sealed dump is read from --dump-bucket with its key, not from --dump-claim"
  valid secret_version "$DUMP_KEY_SECRET" ||
    die "$cmd: --dump-key-secret '$DUMP_KEY_SECRET' is not projects/<project>/secrets/<name>/versions/<number>, whose number is never latest"
  valid sha256 "$DUMP_MANIFEST_SHA256" || die "$cmd: --dump-manifest-sha256 '$DUMP_MANIFEST_SHA256' is not 64 lower-case hex digits"
  [ -s "$RESTORE_CA_FILE" ] ||
    die "$cmd: $RESTORE_CA_FILE holds no root certificates, with which the restore's pod checks Google's; set SSL_CERT_FILE to a file that does"
}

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

dump_place_check() {
  local cmd=$1 bucket=$2 claim=$3
  if [ -n "$claim" ]; then
    [ -z "$bucket" ] || die "$cmd: --dump-bucket and --dump-claim are two places of one dump; give one"
    valid pod "$claim" || die "$cmd: --dump-claim '$claim' is no name of a PersistentVolumeClaim"
    return 0
  fi
  [ -n "$bucket" ] || die "$cmd: --dump-bucket <bucket> is required: $4"
  valid bucket "$bucket" || die "$cmd: --dump-bucket '$bucket' is not a bucket name"
}

accept_dump_check() {
  local cmd=$1 at=${OPT[accept-dump]:-} why=${OPT[accept-dump-reason]:-}
  [ -n "$at$why" ] || return 0
  valid rfc3339 "$at" || die "$cmd: --accept-dump '$at' is not an RFC3339 time: the snapshot_time of the dump's manifest.json"
  [[ -n $why && $why != *$'\n'* && $why != *$'\r'* ]] || die "$cmd: --accept-dump needs --accept-dump-reason: one line that says why this run takes a dump that old"
}

claims_fit() {
  local cmd=$1 sc=$2 why=$3 have quotas text lines=() entry claims="" known="" sum=0 replaced=${CLAIMS_REPLACED_GI:-}
  shift 3
  have=$(kube_read get pvc -o name) ||
    die "$cmd: kubectl could not list the claims of $NS, so which of the run's claims are there already is unknown; nothing was created"
  for entry; do
    if [ -z "$replaced" ] && grep -qxF "persistentvolumeclaim/${entry% *}" <<<"$have"; then
      known+="${known:+, }${entry% *}"
    else
      claims+="${claims:+, }${entry}Gi"
      sum=$((sum + ${entry##* }))
    fi
  done
  claims="the run's claims ($claims: ${sum}Gi${known:+; already in $NS and so in used: $known}${replaced:+; the ${replaced}Gi of the claims they replace goes first})"
  quotas=$(kube_read get resourcequota -o json) ||
    die "$cmd: kubectl could not list the ResourceQuotas of $NS (resourcequotas: list), so $claims are unchecked against its storage quota; nothing was created"
  # shellcheck disable=SC2016 # $sc, $need and the rest are jq's variables
  text=$(jq -r --arg sc "$sc" --argjson need $(((sum - ${replaced:-0}) * 1073741824)) '
    def bytes: (capture("^(?<n>[0-9]+(\\.[0-9]+)?)(?<u>Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$") // error("\(.) is no Kubernetes quantity"))
      | (.n | tonumber) * {"": 1, k: 1e3, M: 1e6, G: 1e9, T: 1e12, P: 1e15, E: 1e18, Ki: 1024, Mi: 1048576, Gi: 1073741824,
        Ti: 1099511627776, Pi: 1125899906842624, Ei: 1152921504606846976}[.u // ""];
    def gi: . / 1073741824 * 10 | floor | . / 10 | tostring | sub("\\.0$"; "") + "Gi";
    [.items[] | .metadata.name as $q | .status as $s | ($s.hard // {} | keys[])
      | select(. == "requests.storage" or . == $sc + ".storageclass.storage.k8s.io/requests.storage") as $k
      | ($s.hard[$k] | bytes) as $h | ($s.used[$k] // "0" | bytes) as $u
      | {short: ($h - $u < $need), words: "quota \($q)\u0027s \($k): \($h | gi) hard, \($u | gi) used, \($h - $u | gi) free"}]
    | (map(.words) | join("; ")), (map(select(.short) | .words) | join("; "))' <<<"$quotas") ||
    die "$cmd: a ResourceQuota of $NS holds a storage amount that is no Kubernetes quantity (above); nothing was created"
  mapfile -t lines <<<"$text"
  if [ -z "${lines[0]}" ]; then
    note "$cmd: no ResourceQuota of $NS sets requests.storage or $sc.storageclass.storage.k8s.io/requests.storage, so $claims meet no storage limit"
  elif [ -n "${lines[1]:-}" ]; then
    die "$cmd: $claims do not fit ${lines[1]}; nothing was created$why. $NS holds now: $(kube_read get pvc -o json 2>/dev/null |
      jq -r '[.items[]? | "\(.metadata.name) \(.spec.resources.requests.storage)"] | join(", ")')"
  else
    note "$cmd: $claims fit ${lines[0]}"
  fi
}

cmd_restore() {
  parse "namespace run dump-bucket dump-claim dump-prefix dump-key-secret dump-manifest-sha256 restore-service-account jobs accept-dump accept-dump-reason accept-private-projects accept-private-reason" "" "$@"
  positional 0 "no positional arguments"
  dump_check_opts restore
  use_run
  require_own_issuer
  restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS" "$DUMP_CLAIM"
}

copy_migrate_first() {
  if state_is '.restore.dump_prefix != null' && ! copy_image_migrated dispatch; then
    ensure_daemons
    put_loadgen
    prepare_migrate
  fi
}

cmd_copy() {
  parse "namespace run multiple baseline-documents baseline-comments baseline-asks private-projects public-projects recovery-point build-start mix migrate-deadline migrate-image title-check-accept index-allowance unindexed-documents" "resume" "$@"
  positional 0 "no positional arguments"
  local resume=false snapshot build_start mix=${OPT[mix]:-} write_from="" write_to=""
  [ -z "${OPT[resume]:-}" ] || resume=true
  copy_check_opts copy false
  if [ -n "$mix" ]; then
    [ -f "$mix" ] || die "copy: --mix '$mix' is not a file"
    write_from=$(jq -er '.source.from' "$mix") || die "copy: --mix '$mix' holds no source.from"
    write_to=$(jq -er '.source.to' "$mix") || die "copy: --mix '$mix' holds no source.to"
    valid rfc3339 "$write_from" || die "copy: --mix '$mix' source.from is not an RFC3339 timestamp"
    valid rfc3339 "$write_to" || die "copy: --mix '$mix' source.to is not an RFC3339 timestamp"
  fi
  use_run
  require_own_issuer
  file_search_fits copy "$(run_settings)" "" "bring the run up with up"
  copy_migrate_image
  snapshot=$(copy_snapshot copy)
  build_start=$(copy_build_start copy)
  ! state_is '.restore.kind != "seed" and (.restore != null or .database == "cloudsql")' || public_projects_check copy "${OPT[public-projects]:-}"
  trap dispatch_rank_cancel EXIT
  exit_on_signal
  copy_migrate_first
  copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "${OPT[private-projects]}" "$resume" "$snapshot" "$build_start" "$write_from" "$write_to" 0
}

cmd_replay_mix() {
  graph_bound_split "$@"
  parse "namespace run migrate-deadline $REPLAY_MIX_VALUE_FLAGS" "search-replace-missing" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 1 "NAME"
  local name=${POS[0]} mix=${OPT[mix]:-} rate=${OPT[rate-multiple]:-} sess=${OPT[session-multiple]:-}
  local hour=${OPT[mix-hour]:-} duration=${OPT[duration]:-} probe=${OPT[probe]:-}
  valid step "$name" || die "replay-mix: NAME '$name' may hold only letters, digits, '.', '_' and '-'"
  replay_mix_check_opts replay-mix
  replay_mix_validate_arms
  use_run
  [ -z "$SOURCE_DATA" ] || db_readings_seed_only replay-mix
  require_own_issuer
  ci_lane_builds_check replay-mix "$(state .dispatch_commit)"
  trap 'replay_writers_cancel; replay_pod_clocks_cancel; outbox_watch_end; replay_deleted_watch_cancel' EXIT
  exit_on_signal
  replay_mix_run "$name" "$mix" "$rate" "$sess" "$hour" "$duration" "$probe"
}

go_duration_seconds() {
  local d=${1#+}
  if [ "$d" = 0 ]; then
    echo 0
    return 0
  fi
  [[ $d =~ ^(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+$ ]] || return 1
  awk -v d="$d" 'BEGIN {
    f["ns"] = 1e-9; f["us"] = 1e-6; f["µs"] = 1e-6; f["μs"] = 1e-6; f["ms"] = 1e-3; f["s"] = 1; f["m"] = 60; f["h"] = 3600
    while (match(d, /^([0-9]+(\.[0-9]*)?|\.[0-9]+)/)) {
      n = substr(d, 1, RLENGTH) + 0
      d = substr(d, RLENGTH + 1)
      match(d, /^[^0-9.]+/)
      total += n * f[substr(d, 1, RLENGTH)]
      d = substr(d, RLENGTH + 1)
    }
    if (total > 9223372036.854775807) exit 1
    printf "%.9f\n", total
  }'
}

go_duration_positive() {
  local s
  s=$(go_duration_seconds "$1") && awk -v s="$s" 'BEGIN { exit !(s > 0) }'
}

replay_mix_validate_arms() {
  local delay=${OPT[fault-delay]:-} plant=${OPT[fault-plant]:-} fleet=${OPT[fleet]:-}
  if [ -n "$delay" ]; then
    if ! [[ $delay =~ ^[A-Z]+\ [^=]+=(.+)$ ]] || ! go_duration_positive "${BASH_REMATCH[1]}"; then
      die "replay-mix: --fault-delay '$delay' is not '<METHOD> <route>=<duration>', a duration Go's time.ParseDuration takes and above 0 (for example 'GET /api/v1/issues/{key}=250ms' or '...=1.5s')"
    fi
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

replay_fleet_has() {
  local pairs pair
  IFS=, read -r -a pairs <<<"$1"
  for pair in "${pairs[@]}"; do
    [ "${pair%%:*}" = "$2" ] && return 0
  done
  return 1
}

replay_fleet_builds() {
  local pairs pair
  IFS=, read -r -a pairs <<<"$1"
  for pair in "${pairs[@]}"; do
    printf '%s %s\n' "${pair%%:*}" "${pair#*:}"
  done
}

replay_fleet_deployment() { printf '%sdispatch-%s\n' "$P" "${1:0:12}"; }

replay_dispatch_pods() {
  kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
    jq -r '.items[] | select(.metadata.deletionTimestamp == null) | .metadata.name'
}

# replay_log_lines POD STARTED NEWEST: POD's log for the life of its container that started at STARTED,
# or that runs where STARTED is empty. NEWEST names the file that holds the newest second's first position
# and the second, and NEWEST.again gets how often a follow was started again.
replay_log_lines() {
  : >"$3"
  # Without -W interactive, mawk reads no line of a pipe before its buffer is full.
  replay_log_follows "$@" | awk -W interactive -v newest_file="$3" "$REPLAY_LOG_LINES"
}

# A follow is asked about once it has been silent for ask seconds.
replay_log_follows() {
  local pod=$1 started=$2 newest=$3 log=(kubectl -n "$NS" exec "$1" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" -positions -timestamps) follow from="" at="" position second running line silent=0 ask=$REPLAY_LOG_SILENT_SECONDS again=0 gone=0 rc
  set +e
  "${log[@]}" -follow 2>"$newest.said" &
  follow=$!
  while :; do
    if read -r position second <"$newest" && [ "$position" != "$from" ]; then from=$position at=$second silent=0 ask=$REPLAY_LOG_SILENT_SECONDS; fi
    if [ -n "$follow" ] && ! kill -0 "$follow" 2>/dev/null; then
      wait "$follow"
      rc=$?
      [ "$rc" != 0 ] || return 0
      replay_log_follow_end
      if ((rc == 3 || rc == 4)); then
        printf '%s: %s\n' "$pod" "$(server_log_said "$newest.said")" >"$newest.log-stopped"
        return 0
      fi
      silent=$ask
    fi
    if ((silent < ask)); then
      sleep 1
      silent=$((silent + 1))
      continue
    fi
    ask=$((silent + (${#follow} > 0 ? REPLAY_LOG_QUIET_SECONDS : REPLAY_LOG_SILENT_SECONDS)))
    running=$(kube_for 20 get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
      jq -r --arg p "$pod" '[.items[] | select(.metadata.name == $p) | .status.containerStatuses[]? | select(.name == "envoy-dispatch") | .state | .running.startedAt // (if .waiting then "waiting" else empty end)][0] // ""') || continue
    [ "$running" != waiting ] || continue
    started=${started:-$running}
    if [ -z "$running" ] || [ "$running" != "$started" ]; then
      if [ -n "$follow" ] && ((gone++ < 3)); then
        ask=$((silent + 1))
        continue
      fi
      replay_log_follow_end
      printf '%s\n' "$pod" >"$newest.cut"
      return 0
    fi
    line=$(kube_for 20 "${log[@]:3}" -tail=1 2>/dev/null)
    [[ $line =~ ^[0-9]+\ ([0-9-]+T[0-9:]{8}) ]] || continue
    ! read -r position second <"$newest" || from=$position at=$second
    [[ ${BASH_REMATCH[1]} > $at ]] || continue
    replay_log_follow_end
    again=$((again + 1)) silent=0 ask=$REPLAY_LOG_SILENT_SECONDS
    printf '%s\n' "$again" >"$newest.again"
    "${log[@]}" -follow ${from:+-from="$from"} 2>"$newest.said" &
    follow=$!
  done
}

replay_log_follow_end() {
  local until=$((EPOCHSECONDS + REPLAY_LOG_STOP_SECONDS))
  [ -n "$follow" ] || return 0
  kill -TERM "$follow" 2>/dev/null
  while ((EPOCHSECONDS < until)); do
    kill -0 "$follow" 2>/dev/null || break
    sleep 0.1
  done
  kill -KILL "$follow" 2>/dev/null
  wait "$follow" 2>/dev/null
  follow=""
  printf '\001\n'
}

replay_logs_follow() {
  local name=$1 dir=$2 pod dep ip started file
  while IFS='|' read -r pod dep ip started; do
    [ -n "$pod" ] || continue
    [[ $REPLAY_LOG_SEEN == *" $pod "* ]] && continue
    REPLAY_LOG_SEEN+="$pod "
    REPLAY_POD_DEPLOYMENT[$pod]=$dep
    REPLAY_POD_ADDRESS[$pod]=${ip:+$ip:$REPLAY_METRICS_PORT}
    file=$dir/final-metrics-$pod.log
    replay_log_lines "$pod" "$started" "$RUN_DIR/tmp/follow-$name-$pod" | gzip -6 >"$file" &
    REPLAY_LOG_PIDS+=("$!")
    note "replay-mix $name: following $pod's log into ${file##*/}, compressed"
  done < <(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
    jq -r --arg l "$DEPLOYMENT_LABEL" '.items[] | select(.metadata.deletionTimestamp == null) | [.metadata.name, (.metadata.labels[$l] // ""), (.status.podIP // ""),
      ([.status.containerStatuses[]? | select(.name == "envoy-dispatch") | .state.running.startedAt // empty][0] // "")] | join("|")')
}

replay_logs_stop() {
  local name=$1 pid pod again counts="" cut="" stopped
  for pid in ${REPLAY_LOG_PIDS[@]+"${REPLAY_LOG_PIDS[@]}"}; do
    [ -n "$pid" ] || continue
    wait "$pid" 2>/dev/null || true
  done
  REPLAY_LOG_PIDS=()
  for pod in $REPLAY_LOG_SEEN; do
    again=$(cat -- "$RUN_DIR/tmp/follow-$name-$pod.again" 2>/dev/null) || again=0
    counts+="${counts:+, }$pod $again"
    [ ! -s "$RUN_DIR/tmp/follow-$name-$pod.cut" ] || cut+="${cut:+, }$pod"
  done
  note "replay-mix $name: how often the follow of each Dispatch pod's log was started again, since the pod logged on and the follow did not: ${counts:-no pod was followed}"
  [ -z "$cut" ] || note "replay-mix $name: the servers of these pods ended before their logs were read to the end, so final-metrics-<pod>.log lacks their last lines: $cut"
  ! stopped=$(server_log_stopped) || die "replay-mix $name: the log of $stopped"
}

settings_lacking() {
  # shellcheck disable=SC2016 # $want is jq's variable
  jq -r --argjson want "$(printf '%s\n' "$@" | jq -Rsc 'split("\n") | map(select(. != ""))')" \
    '$want - (.settings_table // []) | join(" ")' "$STATE"
}

replay_mix_hooks_check() {
  local want=() lacks
  [ -z "${OPT[fault-delay]:-}" ] || want+=(DISPATCH_TEST_ROUTE_DELAY)
  [ -z "${OPT[fault-plant]:-}" ] || want+=(DISPATCH_TEST_PLANT_ITEM)
  ((${#want[@]} > 0)) || return 0
  lacks=$(settings_lacking "${want[@]}") || die "$CMD: reading the run's settings table from state.json failed"
  [ -z "$lacks" ] ||
    die "$CMD: the image $(state .images.dispatch) lists no $lacks in its settings table (envoy-dispatch settings, read by its probe), so its server would read none of the test hooks --fault-delay and --fault-plant set and the run's controls would pass with no delay and no planted item; stopped before any load"
}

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
    kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/$d" --timeout="${POD_WAIT_SECONDS}s" >/dev/null ||
      die "replay-mix: Dispatch ($d) did not finish rolling with the test hooks within $POD_WAIT_SECONDS s"
  done
  wait_dispatch_healthy
}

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
      elif [ "$name" = "$SWAP_STEP" ]; then
        swap_watch "$name" $((sec - elapsed)) || return 0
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
  [ "$name" != "$SWAP_STEP" ] || swap_watch "$name" || :
}

replay_window_plan() {
  local from=$1 warmup_s=$2 window_s=$3
  REPLAY_START_S=$from
  REPLAY_WINDOW_START_S=$((from + warmup_s))
  [ -z "$REPLAY_WARMUP_FROM" ] ||
    REPLAY_WINDOW_START_S=$((($(date -d "$REPLAY_WARMUP_FROM" +%s) + warmup_s) / 60 * 60 + 60))
  REPLAY_WINDOW_END_S=$((REPLAY_WINDOW_START_S + window_s))
}

replay_load_read() {
  local start s
  start=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$1/meta.json" 2>/dev/null | jq -r '.start // ""' 2>/dev/null) || return 1
  [ -n "$start" ] && s=$(date -u -d "$start" +%s 2>/dev/null) && ((s > 0)) || return 1
  REPLAY_LOAD_S=$s
}

replay_lists_made() {
  kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$1/meta.json" 2>/dev/null | jq -e '.lists_s != null' >/dev/null 2>&1
}

# The load of the loadgen run JOB, which writes its meta.json into STEP. COMMAND starts what that load
# waits for once its lists are made; it runs with errexit off, so it ends the run itself when it fails.
replay_lists_wait() {
  local name=$1 dir=$2 step=$3 job=$4 load="the replay" began rc
  shift 4
  [ "$step" = "$name" ] || load="the pre-window phase's replay"
  began=$(now) REPLAY_LOAD_S=0
  note "replay-mix $name: waiting up to $REPLAY_LISTS_SECONDS s for $load to make its lists from the copy and begin its load"
  until replay_load_read "$step"; do
    if (($# > 0)) && replay_lists_made "$step"; then
      "$@"
      set --
      began=$(now)
      continue
    fi
    if { rc=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $rc =~ ^[0-9]+$ ]]; } ||
      server_log_stopped >/dev/null || runner_ended >/dev/null || runner_unrecorded "$job"; then
      # The load can begin and the replay end between the two reads.
      ! replay_load_read "$step" || break
      note "replay-mix $name: no load began, since $load, its runner pod or a server's log ended first, so no timed arm fires"
      return 1
    fi
    (($(now) - began < REPLAY_LISTS_SECONDS)) || {
      note "replay-mix $name: $load has not made its lists within $REPLAY_LISTS_SECONDS s; stopping it"
      runner_wait "$job" 0 "$dir" >/dev/null || true
      [ "$REPLAY_PHASE_JOB" != "$job" ] || REPLAY_PHASE_JOB=""
      die "replay-mix $name: $load was still making its lists from the copy after $REPLAY_LISTS_SECONDS s (REPLAY_LISTS_SECONDS), so it was stopped and no load was sent"
    }
    sleep "$REPLAY_LISTS_POLL_SECONDS"
  done
  note "replay-mix $name: $load's load began at $(hold_at "$REPLAY_LOAD_S")"
}

replay_window_read() {
  local start="" end="" s e
  { IFS= read -r start && IFS= read -r end; } < <(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$1/meta.json" 2>/dev/null |
    jq -r '(.window_start // ""), (.window_end // "")' 2>/dev/null)
  [ -n "$start" ] && [ -n "$end" ] && s=$(date -u -d "$start" +%s 2>/dev/null) && e=$(date -u -d "$end" +%s 2>/dev/null) && ((s > 0 && e > s)) ||
    return 1
  REPLAY_WINDOW_START_S=$s REPLAY_WINDOW_END_S=$e
}

replay_window_wait() {
  local latest=$((REPLAY_START_S + $(replay_warmup_seconds) + REPLAY_WINDOW_POLL_SECONDS))
  [ -z "$REPLAY_WARMUP_FROM" ] || latest=$((latest + FULL_MINUTE_SECONDS))
  until replay_window_read "$1"; do
    (($(now) < latest)) || {
      note "replay-mix $1: the replay's meta.json holds no window $((latest - REPLAY_START_S)) s after its start"
      return 1
    }
    sleep "$REPLAY_WINDOW_POLL_SECONDS"
  done
}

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
  REPLAY_KILLED_POD=$pod REPLAY_KILLED_AT=$(hold_at "$(now)")
}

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

replay_arm_rollout() {
  local name=$1 commit=${OPT[to-commit]} image job
  image=$(image_for_commit "$commit")
  if ! dispatch_rollout "$commit" "$image" "$RUN_DIR/steps/$name/rollout.json"; then
    outbox_watch_end
    for job in "replay-mix-$name" "pg-$name" "scrape-$name"; do
      runner_stop "$job" TERM || note "replay-mix $name: stopping the runner job $job returned non-zero"
    done
    stub_embed_stop "replay-mix $name"
    die "replay-mix $name: --rollout-at stopped the run, since no server of $commit may start: $MIGRATE_ERROR"
  fi
  note "replay-mix $name: --rollout-at rolled Dispatch to $image (commit $commit) at offset ${OPT[rollout-at]}"
}

replay_arm_drain() {
  local name=$1 d
  d=$(replay_fleet_deployment "${OPT[drain]}")
  scale_to "$d" 0 "" "$BUILD_LABEL=$d"
  note "replay-mix $name: --drain-at scaled the fleet build $d (commit ${OPT[drain]}) to 0 at offset ${OPT[drain-at]}"
}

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
      '. + [{pod: $p, address: (if $a == "" then null else $a end), start_time: (if $s == "" then null else $s end), ended: $e, final_log: $f}]' <<<"$records")
  done
  printf '%s\n' "$records" >"$dir/pods.json"
}


replay_pod_clocks_cancel() {
  [ -z "${REPLAY_POD_CLOCK_PID:-}" ] || {
    kill -TERM "$REPLAY_POD_CLOCK_PID" 2>/dev/null || true
    wait "$REPLAY_POD_CLOCK_PID" 2>/dev/null || true
  }
  [ -z "${REPLAY_POD_CLOCK_SECRET:-}" ] || rm -f -- "$REPLAY_POD_CLOCK_SECRET"
  REPLAY_POD_CLOCK_PID="" REPLAY_POD_CLOCK_SECRET=""
}

replay_pod_clocks_start() {
  local name=$1 dir=$2 due=$((EPOCHSECONDS + 180)) limit
  REPLAY_POD_CLOCK_PID="" REPLAY_POD_CLOCK_SECRET=""
  [ "${OPT[pod-clocks]:-off}" = on ] || return 0
  rm -f -- "$dir/pod-clocks.ready" "$dir/pod-clocks.stop"
  printf '%s\n' '{"schema":1,"errors":["clock observer did not complete"]}' >"$dir/pod-clocks.json"
  if [ "$(state '.database // "incluster"')" = cloudsql ]; then
    note "replay-mix $name: pod clocks have no holder-local direct Postgres URL for this external database; clock coverage stays unmeasured"
    return 0
  fi
  REPLAY_POD_CLOCK_SECRET=$(umask 077 && mktemp "$RUN_DIR/tmp/pod-clock-pg.XXXXXX") ||
    die "replay-mix $name: making the private pod-clock database URL file failed"
  pg_url >"$REPLAY_POD_CLOCK_SECRET"
  limit=$((REPLAY_LISTS_SECONDS + $(replay_warmup_seconds) + $(duration_seconds "${OPT[duration]}") + 2 * REPLAY_DRAIN_SECONDS + 2 * REPLAY_SCRAPE_INTERVAL + 900))
  GOMAXPROCS="${GOMAXPROCS:-1}" GOMEMLIMIT="${GOMEMLIMIT:-512MiB}" timeout -k 30 "$limit" "$LOADGEN" pod-clocks -namespace "$NS" -selector "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -pg-file "$REPLAY_POD_CLOCK_SECRET" \
    -out "$dir/pod-clocks.json" -ready "$dir/pod-clocks.ready" -stop "$dir/pod-clocks.stop" >"$dir/pod-clocks.log" 2>&1 &
  REPLAY_POD_CLOCK_PID=$!
  while [ ! -f "$dir/pod-clocks.ready" ] && kill -0 "$REPLAY_POD_CLOCK_PID" 2>/dev/null && ((EPOCHSECONDS < due)); do sleep 1; done
  if [ ! -f "$dir/pod-clocks.ready" ]; then
    note "replay-mix $name: pod clock observer did not become ready within 180 s; clock coverage stays unmeasured"
    replay_pod_clocks_cancel
  fi
}

replay_pod_clocks_stop() {
  local name=$1 dir=$2 due=$((EPOCHSECONDS + 180))
  [ "${OPT[pod-clocks]:-off}" = on ] || return 0
  if [ -n "${REPLAY_POD_CLOCK_PID:-}" ]; then
    : >"$dir/pod-clocks.stop"
    while kill -0 "$REPLAY_POD_CLOCK_PID" 2>/dev/null && ((EPOCHSECONDS < due)); do sleep 1; done
    replay_pod_clocks_cancel
  fi
  runner_put "$dir/pod-clocks.json" "/work/steps/$name/pod-clocks.json"
}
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

replay_deleted_watch_cancel() {
  local pid
  for pid in "${REPLAY_POD_WATCH_PID:-}" "${REPLAY_POD_PARSE_PID:-}"; do
    [ -n "$pid" ] || continue
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
}

replay_deleted_watch_start() {
  local name=$1 dir=$2 rv bound
  REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
  rv=$(jq -er '.metadata.resourceVersion | strings | select(length > 0)' "$dir/pods-window-start.json" 2>/dev/null) || {
    note "replay-mix $name: start listing has no resourceVersion; deleted pods stay unmeasured"
    return 0
  }
  printf '%s\n' "$rv" >"$dir/pods-watch.resource-version"
  mkfifo "$dir/pods-watch.pipe" || die "making the deleted-pod watch pipe failed"
  bound=$((REPLAY_LISTS_SECONDS + run_seconds + 600))
  timeout "$bound" kubectl -n "$NS" get --raw \
    "/api/v1/namespaces/$NS/pods?watch=1&labelSelector=${RUN_LABEL//\//%2F}%3D$RUN&resourceVersion=$rv&timeoutSeconds=$bound" \
    >"$dir/pods-watch.pipe" 2>"$dir/pods-watch.log" &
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
    [ -e "$dir/pods-watch.parser-status" ] || complete=true
    kill -TERM "$REPLAY_POD_WATCH_PID" 2>/dev/null || complete=false
    wait "$REPLAY_POD_WATCH_PID" || watch_rc=$?
    wait "$REPLAY_POD_PARSE_PID" || parse_rc=$?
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

DISTURBED_PODS_FILE=disturbed-pods.json
DISTURBED_POD_REASONS='["Preempting","Evicted","Preempted","TaintManagerEviction"]'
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
    --rawfile events_error <(printf '%s' "$why") --arg dl "$DEPLOYMENT_LABEL" --arg rl "$ROLE_LABEL" --argjson reasons "$DISTURBED_POD_REASONS" "$DISTURBED_PODS_JQ"); then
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

replay_disturbed_pods() {
  disturbed_pods_json "$2/$DISTURBED_PODS_FILE" "replay-mix $1" || return 0
  runner_put "$2/$DISTURBED_PODS_FILE" "/work/steps/$1/$DISTURBED_PODS_FILE"
}

replay_layout_json() {
  local name=$1 dir=$2 pod
  # shellcheck disable=SC2016 # $n, $s, $d, $p, $seen, $servers, $claim and $stopped are jq's variables
  for pod in $REPLAY_LOG_SEEN; do printf '%s\t%s\n' "$pod" "${REPLAY_POD_DEPLOYMENT[$pod]:-}"; done |
    deployments_jq '. as $s | {layout: (.layout // "all"), deployments: [deployments[] | {name, roles, replicas: (if .name == $stopped then 0 else .replicas end), cpu, memory, pools}],
        version_pass: ("DISPATCH_VERSION_PASS" as $n | if (.settings_table // []) | index($n) then {value: "off", set: true}
          else {value: null, set: false, why: "the build lists no \($n) in its settings table"} end)}
      | .deployments as $d | . + {pods: [$seen | split("\n")[] | select(. != "") | split("\t") | {pod: .[0], deployment: .[1]} as $p | $p + {roles: ([$d[] | select(.name == $p.deployment) | .roles][0] // [])}],
        bus: {image: $s.images.nats, servers: $servers, claim_gib: ($s.hub_claim_gi // $claim), storage_class: $s.storage_class},
        listeners: [($s.listeners // ["listener"])[] | {name: ., image: (if . == "listener" then $s.images.listener else $s.images.dispatch end)}]}' \
      --rawfile seen /dev/stdin --argjson servers "${#HUB_PODS[@]}" --argjson claim "$HUB_CLAIM_DEFAULT_GI" --arg stopped "${REPLAY_NO_WORKER:+$DISPATCH_WORKER}" >"$dir/layout.json"
}

replay_listing() {
  local listing slices
  listing=$(kube_read get deployments,pods -l "$RUN_LABEL=$RUN" -L "$DEPLOYMENT_LABEL,$API_LABEL" -o wide 2>&1) ||
    listing="kubectl get deployments,pods failed: $listing"
  note "replay-mix $1: the copy's Deployments and pods at the window's start:"$'\n'"$listing"
  slices=$(kube_read get endpointslices.discovery.k8s.io -l "kubernetes.io/service-name=${P}dispatch" \
    -o 'custom-columns=SLICE:.metadata.name,POD:.endpoints[*].targetRef.name,READY:.endpoints[*].conditions.ready' 2>&1) ||
    slices="the Service's endpoints were not read: $slices"
  note "replay-mix $1: the endpoints of Service ${P}dispatch at the window's start:"$'\n'"$slices"
}

replay_collect() {
  local name=$1 dir=$2 since=$3 logf base
  for logf in "$dir"/final-metrics-*.log; do
    [ -e "$logf" ] || continue
    base=${logf##*/}
    runner_put_whole "$logf" "/work/steps/$name/$base"
  done
  replay_layout_json "$name" "$dir"
  runner_put "$dir/layout.json" "/work/steps/$name/layout.json"
  [ ! -f "$dir/rollout.json" ] || runner_put "$dir/rollout.json" "/work/steps/$name/rollout.json"
  replay_stand_ins "$dir" >"$dir/stand-ins.json" || die "replay-mix $name: could not write stand-ins.json from $STATE"
  runner_put "$dir/stand-ins.json" "/work/steps/$name/stand-ins.json"
  state '{jobs: [(.copy.migrate_jobs // {})[] | del(.error, .log_lost)]}' >"$dir/migrate-jobs.json" || die "replay-mix $name: could not write migrate-jobs.json from $STATE"
  runner_put "$dir/migrate-jobs.json" "/work/steps/$name/migrate-jobs.json"
  replay_window_read "$name" || true
  hub_store_json "$REPLAY_WINDOW_START_S" "$REPLAY_WINDOW_END_S" >"$dir/$HUB_STORE_FILE" || die "replay-mix $name: could not write $HUB_STORE_FILE from $RUN_DIR/$HUB_STORE_READINGS"
  runner_put "$dir/$HUB_STORE_FILE" "/work/steps/$name/$HUB_STORE_FILE"
  if [ -f "$RUN_DIR/cgroup.jsonl" ]; then
    cp -- "$RUN_DIR/cgroup.jsonl" "$dir/cgroup.jsonl" || die "replay-mix $name: copying the run's cgroup samples failed"
    runner_put "$dir/cgroup.jsonl" "/work/steps/$name/cgroup.jsonl"
    awk -v s="${since:0:19}" 'index($0, "{\"at\":\"") == 1 && substr($0, 8, 19) >= s && substr($0, length($0)) == "}"' "$dir/cgroup.jsonl" |
      gzip -c >"$dir/cgroup-step.jsonl.gz" || die "replay-mix $name: cutting the step's cgroup samples from the run's failed"
    runner_put "$dir/cgroup-step.jsonl.gz" "/work/steps/$name/cgroup-step.jsonl.gz"
  fi
  if [ -f "$RUN_DIR/replay-prepared.json" ]; then
    cp -- "$RUN_DIR/replay-prepared.json" "$dir/replay-prepared.json" || die "copying replay preparation record failed"
    runner_put "$dir/replay-prepared.json" "/work/steps/$name/replay-prepared.json"
  fi
  # shellcheck disable=SC2016 # $1 is the runner's sh variable
  runner_exec sh -c 'd=/work/steps/$1; for f in /work/copy/copy.json /work/copy/copy-steps.json /work/copy/census-*.md /work/copy/rank-*.json; do [ -e "$f" ] && cp -f "$f" "$d/"; done; for f in /work/stage-logs/postgres-*; do [ -e "$f" ] && ln -f "$f" "$d/"; done; exit 0' sh "$name" ||
    note "replay-mix $name: copying copy.json, the rankings and the copy's and seed's Postgres logs into the step dir failed; job-files ships what it finds"
  kube exec "$RUNNER_POD" -c runner -- tar -C "/work/steps/$name" --exclude='./final-metrics-*.log' --exclude=./postgres-copy.log -czf - . | tar -C "$dir" -xzf - 2>/dev/null ||
    note "replay-mix $name: copying the step's files back from the runner failed; they stay at /work/steps/$name"
}

REPLAY_STEP_OWN_FILES=(route-answers.json fleet.json images.json layout.json stand-ins.json hub-store.json background-start.json background-end.json meaning-graphs.json bus-stream.json attribution-passes.json ci-lane.json)
REPLAY_LOG_FILES=(copy.json 'census-*.md' 'rank-*.json' migrate-jobs.json db-cpu.json rollout.json phase.json background-before.json background-drain.json background-held.json background-base.json webhooks.json outbox-dump.json
  replay-prepared.json pods-window-deleted.json effects-faults.json instance.json neighbour.json search-records.csv)
# step_files.go keeps these out of the Job's log, since on a copy of production's data they can quote it. On a
# seed's copy the judge in the issue pod reads them there.
REPLAY_SEED_LOG_FILES=(copy-steps.json production-peak.json outbox-healthz.json outbox-watch.jsonl 'goroutines-*.log' cgroup-step.jsonl.gz cgroup.json db-readings.json pod-clocks.json)
REPLAY_SEED_LOG_PHASE_FILES=(phase-rooms.json phase-legion.json phase/meta.json phase/summary.json phase/merges.json phase/webhooks.json 'phase-probes/*')
replay_judge() {
  local name=$1 mix=$2 step=/work/steps/$1 args=() own=() f note_text names="${REPLAY_LOG_FILES[*]}" phase=""
  if [ -z "$SOURCE_DATA" ] && [ "$REPLAY_COPY_SOURCE" = seed ]; then
    names+=" ${REPLAY_SEED_LOG_FILES[*]}" phase="${REPLAY_SEED_LOG_PHASE_FILES[*]}"
  fi
  [ -z "${OPT[embed-query-delays]:-}" ] || args=(-embed-query-delays "$step/query-delays.txt")
  if [ -n "${OPT[production-answers]:-}" ]; then
    runner_put "${OPT[production-answers]}" "$step/production-answers.json"
    args+=(-production-answers "$step/production-answers.json")
  fi
  if [ -n "${OPT[production-tables]:-}" ]; then
    runner_put "${OPT[production-tables]}" "$step/production-tables.json"
    args+=(-production-tables "$step/production-tables.json")
  fi
  [ -z "${OPT[mix-items]:-}" ] || args+=(-mix-items "$step/mix-items-${OPT[mix-items]##*/}")
  [ -z "$REPLAY_BASE_BUILD" ] || args+=(-base-build)
  ! state_is '.sql_proxy != null' || args+=(-sql-proxy)
  [ -z "$SOURCE_DATA" ] || args+=(-no-statement-text)
  for note_text in ${REPORT_NOTES[@]+"${REPORT_NOTES[@]}"}; do args+=(-report-note "$note_text"); done
  note "replay-mix $name: assembling the judge's input in the runner (loadgen judge-input)"
  runner_exec -t "$STEP_FILES_SECONDS" /work/loadgen judge-input -step "$step" -mix "$mix" ${args[@]+"${args[@]}"} ||
    die "replay-mix $name: loadgen judge-input failed; the judge has no input"
  note "replay-mix $name: writing the step's files to the Job's log (loadgen job-files); loadgen judge reads them from Cloud Logging in the issue pod"
  for f in "${REPLAY_STEP_OWN_FILES[@]}"; do own+=("$(step_file "$name" "$f")"); done
  for f in judged-mix.json envoy-processes-window.jsonl.gz; do
    [ "$(step_file "$name" "$f")" != "$f" ] || own+=("$f")
  done
  # shellcheck disable=SC2016 # $1 to $8, $@, $f and $c are the runner's sh's
  runner_exec -t "$STEP_FILES_SECONDS" sh -c 'cd "/work/steps/$1" || exit 1; [ "$3" = judge-input.json ] || cp -f judge-input.json "$3" || exit 1; [ "$4" = meta.json ] || cp -f meta.json "$4" || exit 1; [ "$5" = summary.json ] || cp -f summary.json "$5" || exit 1; run=$2 j=$3 m=$4 s=$5 log=$6 rate=$7 warm=$8; shift 8; for f in '"${REPLAY_STEP_OWN_FILES[*]}"'; do c=$1; shift; [ -e "$f" ] || continue; [ "$f" = "$c" ] || cp -f "$f" "$c" || exit 1; set -- "$@" "$c"; done; exec /work/loadgen job-files -step . -run "$run" "$j" "$m" "$s" $(ls '"$names"' "$warm" "$log" "$rate" 2>/dev/null) $(for f in '"$phase"'; do [ ! -f "$f" ] || printf "%s\n" "$f"; done) "$@"' sh \
    "$name" "${RUN_NAME:-$RUN}" "$(step_file "$name" judge-input.json)" "$(step_file "$name" meta.json)" "$(step_file "$name" summary.json)" "$(prewarm_log_file "$name")" "$(prewarm_rate_file "$name")" \
    "$(step_file "$name" graphs-warm.json)" "${own[@]}" | job_log_keep ||
    die "replay-mix $name: loadgen job-files failed; the judge's input did not reach the Job's log"
}

replay_meaning_graphs_unread() {
  local why="replay-mix was given no --graph-bound, the server build's exact-read bound of each kind that pg-statements -meaning-graphs reads the meaning graphs at"
  note "replay-mix $1: the meaning graphs are not read at the window's edges: $why"
  # shellcheck disable=SC2016
  jq -n --arg why "$why" '{meaning_graphs: null, meaning_graphs_unmeasured: $why}' >"$RUN_DIR/meaning-graphs-$1.json" ||
    die "replay-mix $1: writing meaning-graphs.json failed"
  runner_put "$RUN_DIR/meaning-graphs-$1.json" "/work/steps/$1/meaning-graphs.json"
}

replay_neighbour_start() {
  local name=$1 job=neighbour-$1 login=-C seconds deadline warmup_end=() start=${OPT[neighbour-start-minute]:-0} window_s minutes
  window_s=$(duration_seconds "$3")
  minutes=$((window_s / 60))
  seconds=$(($2 + FULL_MINUTE_SECONDS + window_s + NEIGHBOUR_AFTER_SECONDS))
  [ -z "$REPLAY_WARMUP_END_FILE" ] || warmup_end=(-warmup-min "$REPLAY_WARMUP_MIN" -warmup-end-file "$REPLAY_WARMUP_END_FILE")
  runner_put "$REPLAY_NEIGHBOUR_PROFILE" "/work/steps/$name/neighbour-profile.json"
  endpoints "$job"
  note "replay-mix $name: starting the neighbour load (loadgen neighbour-drive, -start-minute $start, -minutes $minutes, -warmup ${2}s, -full-minute, -duration ${seconds}s, -conns $REPLAY_NEIGHBOUR_CONNS) and waiting for its schedule to start before the replay's load"
  ! state_is '.sql_proxy != null' || login=-P
  runner_start "$login" "$JOB_SECRETS" "$job" /work/loadgen neighbour-drive -dsn-file "$JOB_SECRETS/pg-url" \
    -profile "/work/steps/$name/neighbour-profile.json" -start-minute "$start" -minutes "$minutes" \
    -warmup "${2}s" ${warmup_end[@]+"${warmup_end[@]}"} -full-minute -duration "${seconds}s" \
    -conns "$REPLAY_NEIGHBOUR_CONNS" -out "/work/steps/$name/neighbour.json"
  deadline=$(($(now) + NEIGHBOUR_START_SECONDS))
  until kube_read exec "$RUNNER_POD" -c runner -- grep -qF "$NEIGHBOUR_DRIVING_LINE" "/work/logs/$job.log" 2>/dev/null; do
    if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/logs/$job.rc" 2>/dev/null || (($(now) >= deadline)); then
      replay_neighbour_refuse "$name" "loadgen neighbour-drive did not start its schedule within $NEIGHBOUR_START_SECONDS s, or ended first"
    fi
    sleep 1
  done
  REPLAY_WARMUP_FROM=$(kube_read exec "$RUNNER_POD" -c runner -- sed -n "s/.*$NEIGHBOUR_DRIVING_LINE.*, the warm-up from //p" "/work/logs/$job.log") &&
    [[ $REPLAY_WARMUP_FROM =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?Z$ ]] ||
    replay_neighbour_refuse "$name" "loadgen neighbour-drive's log names no time that its warm-up counts from ('$REPLAY_WARMUP_FROM')"
  printf '%s\n' "$REPLAY_WARMUP_FROM" >"$RUN_DIR/steps/$name/$NEIGHBOUR_FROM_FILE" ||
    replay_neighbour_refuse "$name" "writing $RUN_DIR/steps/$name/$NEIGHBOUR_FROM_FILE failed"
  runner_put "$RUN_DIR/steps/$name/$NEIGHBOUR_FROM_FILE" "/work/steps/$name/$NEIGHBOUR_FROM_FILE"
}

replay_neighbour_refuse() {
  runner_wait "replay-mix-$1" 0 "$RUN_DIR/steps/$1" >/dev/null || true
  die "replay-mix $1: $2, so the replay was stopped and no load was sent; the neighbour load's log is /work/logs/neighbour-$1.log in the runner pod"
}

replay_neighbour_stop() {
  local name=$1 rc
  note "replay-mix $name: stopping the neighbour load at the window's end"
  runner_stop "neighbour-$name" TERM || note "replay-mix $name: stopping loadgen neighbour-drive returned non-zero"
  rc=$(runner_wait "neighbour-$name" "$NEIGHBOUR_STOP_SECONDS" "$2")
  [ "$rc" = 0 ] || note "replay-mix $name: loadgen neighbour-drive ended with $rc; see $2/neighbour-$name.log"
}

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

runner_work_room() {
  local limit used
  limit=$(awk '$1 == "sizeLimit:" { print $2; exit }' "$MANIFESTS/runner.yaml")
  [[ $limit =~ ^([0-9]+)Gi$ ]] || {
    printf 'manifests/runner.yaml names no sizeLimit in Gi for /work (%s)\n' "${limit:-none}" >&2
    return 1
  }
  limit=$((BASH_REMATCH[1] << 30))
  used=$(kube_read exec "$RUNNER_POD" -c runner -- du -sb /work) || return 1
  used=${used%%[[:space:]]*}
  [[ $used =~ ^[0-9]+$ ]] || {
    printf 'du -sb /work in the runner answered no byte count (%s)\n' "${used:-nothing}" >&2
    return 1
  }
  printf '%s\n' $((limit - used - RUNNER_WORK_SPARE_BYTES))
}

# A size at which the log ends in a whole line: a longer line is written in parts.
# shellcheck disable=SC2016 # expanded by the Postgres pod's sh
PG_LOG_END_SCRIPT='i=0
while at=$(stat -c "%i %s" "$1") && size=${at#* }; do
  if [ "$size" = 0 ] || [ -z "$(tail -c "+$size" "$1" | head -c 1)" ]; then echo "$at"; exit 0; fi
  i=$((i + 1)); [ "$i" -lt 20 ] || exit 1
  sleep 0.2
done
exit 1'

# pg_log_at: the uid and restarts of postgres-0, and the inode and size of its private log.
pg_log_at() {
  local pod file
  pod=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=postgres" -o json |
    jq -er --arg pod "${P}postgres-0" '[.items[] | select(.metadata.name == $pod) | .metadata.uid as $uid | .status.containerStatuses[]?
      | select(.name == "postgres") | .restartCount | numbers | "\($uid) \(.)"][0]') || return 1
  file=$(kube_read exec "${P}postgres-0" -c postgres -- sh -c "$PG_LOG_END_SCRIPT" pg-log-end "$PG_LOG_FILE") || return 1
  [[ "$pod $file" =~ ^[^\ ]+\ [0-9]+\ [0-9]+\ [0-9]+$ ]] || return 1
  printf '%s %s\n' "$pod" "$file"
}

pg_log_start() {
  pg_in_cluster || return 0
  mkdir -p -- "${1%/*}"
  PG_LOG_FROM[$1]=$(pg_log_at) || PG_LOG_FROM[$1]=""
}

PG_LOG_ENTRY_BYTES=4352
# shellcheck disable=SC2016 # expanded by the Postgres pod's sh and awk
PG_LOG_READ_SCRIPT='free=$(df -B1 --output=avail "$1" | tail -n 1)
tail -c "+$(($2 + 1))" "$1" | head -c "$3" | LC_ALL=C awk -v most="$4" -v free="$free" "$5" | gzip -6' PG_LOG_KEEP_AWK='function kind(word, text) {
  if (word == "LOG:") sub(/^process [0-9]+ /, "process ", text)
  if (match(text, /^(canceling [a-z ]+ due to [a-z ]+|terminating [a-z ]+ due to [a-z -]+|deadlock detected|could not serialize access due to [a-z \/]+|duplicate key value violates unique constraint|duration|temporary file|process (still waiting for|acquired|avoided deadlock for|detected deadlock while waiting for) [A-Za-z]+ on [a-z]+|connection [a-z]+|disconnection|checkpoint [a-z]+|automatic [a-z]+)/))
    return word " " substr(text, 1, RLENGTH)
  return word " other"
}
{ size = length($0) + 1; seen += size }
!/^\t/ {
  word = ""; left = most; cut = 0
  if (match($0, /^[-0-9]+ [0-9:.]+ [A-Z]+ \[[0-9]+\] [A-Z0-9]+:  /)) {
    split(substr($0, 1, RLENGTH), head, " "); word = head[5]
    if (word !~ /^(DETAIL|HINT|QUERY|CONTEXT|LOCATION|BACKTRACE|STATEMENT):$/) { level = word; message = kind(word, substr($0, RLENGTH + 1, 200)); messages[message]++ }
  }
  gone = (word == "STATEMENT:" || word == "DETAIL:"); entries[word]++
  whole = (level ~ /^(ERROR|FATAL|PANIC):$/ && (word == level || word == "CONTEXT:"))
}
word == "CONTEXT:" {
  line = $0
  if (!sub(/^\t/, "", line)) sub(/^.* CONTEXT:  /, "", line)
  if (match(line, /^(PL\/pgSQL|SQL) function "?[A-Za-z0-9_.$]+/)) {
    line = substr(line, 1, RLENGTH); sub(/^.* "?/, "", line); functions[message SUBSEP line]++
  }
}
gone { bytes[word] += size; next }
!whole && size > left + 1 {
  if (!cut) { cut = 1; cuts++ }
  if (left > 0) { print substr($0, 1, left); kept += left + 1; cut_bytes += size - left - 1 } else cut_bytes += size
  left = 0
  next
}
{ print; kept += size; if (!whole) left -= size }
END {
  printf "{\"read_bytes\": %.0f, \"kept_bytes\": %.0f, \"statement_entries\": %.0f, \"statement_bytes\": %.0f,", seen, kept, entries["STATEMENT:"], bytes["STATEMENT:"]
  printf " \"detail_entries\": %.0f, \"detail_bytes\": %.0f, \"cut_entries\": %.0f, \"cut_bytes\": %.0f,", entries["DETAIL:"], bytes["DETAIL:"], cuts, cut_bytes
  printf " \"entry_bytes\": %.0f, \"free_bytes\": %.0f, \"messages\": [", most, free
  for (k in messages) { printf "%s{\"message\": \"%s\", \"entries\": %.0f}", comma, k, messages[k]; comma = ", " }
  printf "], \"functions\": ["
  comma = ""
  for (k in functions) { split(k, part, SUBSEP); printf "%s{\"message\": \"%s\", \"function\": \"%s\", \"lines\": %.0f}", comma, part[1], part[2], functions[k]; comma = ", " }
  print "]}"
}'

# pg_log_read FILE: what postgres-0's private log gained since pg_log_start FILE, in FILE as gzip. Each ERROR,
# FATAL and PANIC entry and its CONTEXT are whole; every other entry is cut after PG_LOG_ENTRY_BYTES, of which
# judge-input reads the first 4 KiB of a statement (pglog.go's pgLogVerbText); STATEMENT and DETAIL entries,
# which repeat another entry's statement or hold its parameters, are left out. FILE's last line and PG_LOG_LEFT_OUT
# count what was left out, and each kind of message and the functions that its CONTEXT names. It leaves no FILE and
# says why in PG_LOG_WHY where it cannot show that it went through every byte.
pg_log_read() {
  local file=$1 from=${PG_LOG_FROM[$1]:-} to uid restarts inode start uid_now restarts_now inode_now end
  unset 'PG_LOG_FROM[$file]'
  rm -f -- "$file"
  PG_LOG_WHY="" PG_LOG_LEFT_OUT=""
  if [ -z "$from" ]; then
    PG_LOG_WHY="where ${P}postgres-0's log ended at the stage's start was not read"
    return 1
  fi
  if ! to=$(pg_log_at); then
    PG_LOG_WHY="where ${P}postgres-0's log ended at the stage's end was not read"
    return 1
  fi
  read -r uid restarts inode start <<<"$from"
  read -r uid_now restarts_now inode_now end <<<"$to"
  if [ "$uid_now" != "$uid" ]; then
    PG_LOG_WHY="${P}postgres-0 was replaced during the stage, and its log went with the first pod"
  elif [ "$restarts_now" != "$restarts" ]; then
    PG_LOG_WHY="${P}postgres-0 restarted during the stage (restartCount $restarts to $restarts_now), so its log may lack what the first container had not written"
  elif [ "$inode_now" != "$inode" ] || ((end < start)); then
    PG_LOG_WHY="${P}postgres-0's log was replaced or cut during the stage"
  fi
  [ -z "$PG_LOG_WHY" ] || return 1
  if ! postgres_exec -t "$PG_LOG_READ_SECONDS" sh -c "$PG_LOG_READ_SCRIPT" pg-log-read "$PG_LOG_FILE" "$start" "$((end - start))" "$PG_LOG_ENTRY_BYTES" "$PG_LOG_KEEP_AWK" >"$file" ||
    ! PG_LOG_LEFT_OUT=$(pg_log_left_out "$file" "$((end - start))"); then
    rm -f -- "$file"
    PG_LOG_WHY="the stage's $((end - start)) bytes of ${P}postgres-0's log did not come back whole" PG_LOG_LEFT_OUT=""
    return 1
  fi
  if [ "$(jq '.free_bytes < 1048576' <<<"$PG_LOG_LEFT_OUT")" = true ]; then
    rm -f -- "$file"
    PG_LOG_WHY="the volume of ${P}postgres-0's log is full (up --pg-log-volume sizes it), so the log may lack lines of the stage" PG_LOG_LEFT_OUT=""
    return 1
  fi
}

pg_log_left_out() {
  # shellcheck disable=SC2016 # $bytes and $kept are jq's variables
  gzip -dc -- "$1" 2>/dev/null | LC_ALL=C awk 'NR > 1 { kept += length(last) + 1 } { last = $0 } END { printf "%.0f %s\n", kept, last }' |
    jq -ceR --argjson bytes "$2" 'capture("^(?<kept>[0-9]+) (?<said>[{].*)$") | (.kept | tonumber) as $kept | .said | fromjson
      | select(.read_bytes == $bytes and .kept_bytes == $kept and .read_bytes == .kept_bytes + .statement_bytes + .detail_bytes + .cut_bytes)
      | .messages |= sort_by(-.entries, .message) | .functions |= sort_by(-.lines, .message, .function)' 2>/dev/null
}

pg_log_save() {
  local what=$1 file=$2 dest=$3 base=${2##*/} room size
  runner_exec rm -f -- "$dest" || die "$what: removing an earlier $base from the runner failed, and the judge would count it as this stage's"
  if ! pg_log_read "$file"; then
    note "$what: $PG_LOG_WHY, so the run saved no $base, and the judge finds its slow statements unmeasured"
    return 1
  fi
  note "$what: saving what the Postgres pod's log gained since the stage's start, compressed, into $base, whose statements of 1 s or more judge-input counts; $(
    jq -r '"of its \(.read_bytes) bytes it leaves out the \(.statement_bytes) of its \(.statement_entries) STATEMENT entries, the \(.detail_bytes) of its \(.detail_entries) DETAIL entries, and \(.cut_bytes) past the first \(.entry_bytes) of \(.cut_entries) entries that are no error"' <<<"$PG_LOG_LEFT_OUT")"
  size=$(stat -c %s -- "$file")
  if ! room=$(runner_work_room); then
    PG_LOG_WHY="the runner's room under /work was not read, so $base ($size bytes) stayed out of the runner"
    note "$what: $PG_LOG_WHY (above), at $file, and the judge finds its slow statements unmeasured"
    return 1
  fi
  if ((size > room)); then
    PG_LOG_WHY="$base is $size bytes and the runner's /work has room for $room (its sizeLimit less what it holds and $RUNNER_WORK_SPARE_BYTES bytes spare), so it stayed out of the runner"
    note "$what: $PG_LOG_WHY, at $file, and the judge finds its slow statements unmeasured"
    return 1
  fi
  runner_put "$file" "$dest"
}

pg_log_span() {
  local stage=$1 from=$2 to=$3 log=$4 out=$5
  # shellcheck disable=SC2016 # $stage, $from, $to, $log, $why and $left are jq's variables
  jq -n --arg stage "$stage" --arg from "$from" --arg to "$to" --arg log "$log" --arg why "$PG_LOG_WHY" --argjson left "${PG_LOG_LEFT_OUT:-null}" \
    '{stage: $stage, from: $from, to: $to} + (if $log == "" then {reason: $why} else {log: $log} end)
      + (if $left then {messages: $left.messages, functions: $left.functions, left_out: ($left | del(.messages, .functions))} else {} end)' >"$out"
}

replay_pg_log() {
  local name=$1 dir=$2 since=$3 to log=postgres.log
  [ "$(state '.database // "incluster"')" = incluster ] || return 0
  to=$(utc_now)
  pg_log_save "replay-mix $name" "$dir/$log" "/work/steps/$name/$log" || log=""
  pg_log_span window "$since" "$to" "$log" "$dir/postgres-window.json"
  runner_put "$dir/postgres-window.json" "/work/steps/$name/postgres-window.json"
}

pg_stage_log() {
  local stage=$1 since=$2 to log=postgres-$1.log local_dir=$RUN_DIR/stage-logs
  [ "$(state '.database // "incluster"')" = incluster ] || return 0
  to=$(utc_now)
  runner_exec mkdir -p "$STAGE_LOG_DIR" || die "$stage: mkdir $STAGE_LOG_DIR in the runner failed"
  pg_log_save "$stage" "$local_dir/$log" "$STAGE_LOG_DIR/$log" || log=""
  pg_log_span "$stage" "$since" "$to" "$log" "$local_dir/postgres-$stage.json"
  runner_put "$local_dir/postgres-$stage.json" "$STAGE_LOG_DIR/postgres-$stage.json"
}

apply_dispatch_fleet() {
  local name=$1 image=$2 step=$3 ready=$4 values=() probe=() proxy text manifest
  mapfile -t probe < <(probe_values "$ready")
  text=$(manifest_values) && proxy=$(sql_proxy_values servers) || die "replay-mix: reading state.json's values for the fleet build $name failed"
  mapfile -t values <<<"${proxy:+$proxy$'\n'}$text"
  manifest=$(render_manifest "$MANIFESTS/dispatch.yaml" "DISPATCH_NAME=$name" "DISPATCH_ROLE=dispatch" "DISPATCH_BUILD=$name" \
    "ENVOY_IMAGE=$image" "DISPATCH_MIGRATE_STEP=$step" "${PROBE_VALUES[@]}" "${probe[@]}" "${values[@]}") ||
    die "replay-mix: rendering the fleet build $name from manifests/dispatch.yaml failed (above), so it was not applied"
  copy_server_change dispatch "" 0 kube "${SSA[@]}" <<<"$manifest" >/dev/null ||
    die "replay-mix: applying the fleet build $name failed"
  dispatch_env_set "$name"
}

replay_fleet_build_up() {
  local name=$1 d=$2 image=$3 n=$4 commit=$5
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  if "$MIGRATE_CARRIES"; then
    if [ "$(state '.migrate_job != false')" = true ]; then
      migrate_job_run "$d" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on "${PROBE_VALUES[@]}" ||
        die "replay-mix $name: --fleet stopped the run, since no server of the build $d may start: $MIGRATE_ERROR"
    else
      migrate_job_skipped dispatch "the build $d's servers" "$commit" ||
        die "replay-mix $name: --fleet stopped the run, since no server of the build $d may start: $MIGRATE_ERROR"
    fi
    apply_dispatch_fleet "$d" "$image" on /readyz
    dispatch_scale_ready "$d" "$n"
  else
    apply_dispatch_fleet "$d" "$image" "" /healthz
    scale_to "$d" "$n"
  fi
}

replay_mix_fleet_up() {
  local name=$1 sha n d image deployments=() healthz=false
  note "replay-mix $name: --fleet: scaling the single Dispatch deployment to 0 and bringing up the two builds (${OPT[fleet]})"
  scale_to "${P}dispatch" 0
  while read -r sha n; do
    d=$(replay_fleet_deployment "$sha")
    image=$(image_for_commit "$sha")
    replay_fleet_build_up "$name" "$d" "$image" "$n" "$sha"
    "$MIGRATE_CARRIES" || healthz=true
    deployments+=("$d")
    note "replay-mix $name: --fleet: build $d is the image $image (commit $sha) at $n replica(s)"
  done < <(replay_fleet_builds "${OPT[fleet]}")
  REPLAY_DISPATCH_DEPLOYMENTS=("${deployments[@]}")
  ! "$healthz" || wait_dispatch_healthy
}

replay_bus_stream() {
  local name=$1 dir=$2 pods
  isolated nats_box stream info ENVOY_NOTIFICATIONS --json >"$dir/bus-stream.json"
  if ((ISOLATED_RC != 0)); then
    rm -f -- "$dir/bus-stream.json"
    note "replay-mix $name: nats stream info ENVOY_NOTIFICATIONS failed through nats-box, so the step holds no bus-stream.json and the judge finds the bus stream unmeasured"
    return 0
  fi
  # shellcheck disable=SC2016 # $pods, $batched and $window are jq's variables
  if pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
    jq -c '[.items[] | select(.metadata.deletionTimestamp == null) | {pod: .metadata.name,
      outbox_lane_window: ([.spec.containers[]? | select(.name == "envoy-dispatch") | .env[]? | select(.name == "DISPATCH_OUTBOX_LANE_WINDOW") | .value][0])}]
      | sort_by(.pod)') &&
    jq --argjson pods "$pods" --argjson batched "$(state '.bus_allow_batched_set // false')" --argjson window "$(state '.outbox_lane_window // null')" \
      '. + (if $batched then {allow_batched_set_by_setup: true} else {} end)
        + (if $window == null then {} else {outbox_lane_window_set_by_setup: $window} end) + {dispatch_pods: $pods}' \
      "$dir/bus-stream.json" >"$dir/bus-stream.json.new" &&
    mv -- "$dir/bus-stream.json.new" "$dir/bus-stream.json"; then
    runner_put "$dir/bus-stream.json" "/work/steps/$name/bus-stream.json"
  else
    rm -f -- "$dir/bus-stream.json" "$dir/bus-stream.json.new"
    note "replay-mix $name: reading each Dispatch pod's DISPATCH_OUTBOX_LANE_WINDOW from its spec (kubectl get pods) into bus-stream.json failed, so the step holds no bus-stream.json and the judge finds the bus stream unmeasured"
  fi
}

OUTBOX_HEALTHZ_FILE=outbox-healthz.json
OUTBOX_WATCH_FILE=outbox-watch.jsonl
OUTBOX_WATCH_SECONDS=10
OUTBOX_NO_FAST_BATCH_LINE='dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time'
OUTBOX_WATCH_PID=""
OUTBOX_WATCH_NAME="" OUTBOX_WATCH_DIR="" OUTBOX_WATCH_TERM=""
OUTBOX_STALL_SECONDS=60
OUTBOX_DUMP_FILE=outbox-dump.json
OUTBOX_DUMP_DONE=outbox-dump.step
OUTBOX_DUMP_WAIT_SECONDS=120
OUTBOX_DUMP_POLL_SECONDS=5
OUTBOX_DUMP_BYTES=33554432
OUTBOX_AGE_SECONDS=20
OUTBOX_AGE_SQL="select coalesce(floor(greatest((xpath('/row/age/text()', query_to_xml(case when to_regclass('public.event_delivery_outstanding') is null
    then 'select extract(epoch from clock_timestamp() - least(
      (select min(created_at) from public.events where published_at is null and next_attempt_at is null and (payload ->> ''pending'') is distinct from ''true''),
      (select min(created_at) from public.events where published_at is null and next_attempt_at is not null and (payload ->> ''pending'') is distinct from ''true''))) as age'
    else 'select extract(epoch from clock_timestamp() - min(created_at)) as age from public.event_delivery_outstanding' end,
    false, true, '')))[1]::text::numeric, 0)), 0),
  pg_stat_get_tuples_updated(coalesce(to_regclass('public.event_delivery_state'), 'public.events'::regclass))"
OUTBOX_HOLD_RE='dispatch outbox: (took|released|lost) the publisher hold"'

# shellcheck disable=SC2016 # $1 and $2 are awk's fields
OUTBOX_SERIES_AWK='
  function number(v) { return v ~ /^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$/ }
  $1 == "envoy_dispatch_outbox_oldest_unsent_seconds" && number($2) { unsent = $2 }
  ($1 == "envoy_dispatch_outbox_send_seconds_count" || index($1, "envoy_dispatch_outbox_send_seconds_count{") == 1) && number($2) { sent += $2; sends = 1 }
  index($1, "envoy_dispatch_outbox_windows_total{") == 1 && number($2) && match($1, /outcome="[a-z_]+"/) {
    windows = windows (windows == "" ? "" : ",") "\"" substr($1, RSTART + 9, RLENGTH - 10) "\":" $2
  }
  END {
    printf "{\"at\":%s,\"pod\":\"%s\",\"oldest_unsent_seconds\":%s,\"sent\":%s,\"windows\":{%s}}\n", at, pod,
      (unsent == "" ? "null" : unsent), (sends ? sent : "null"), windows
  }'

replay_outbox_healthz() {
  local name=$1 dir=$2 window pod out rc status body error warned records='[]' problems
  window=$(state '.outbox_lane_window // empty')
  while IFS= read -r pod; do
    [ -n "$pod" ] || continue
    rc=0 error=""
    out=$(kube_read exec "$pod" -c envoy-dispatch -- curl -sS --max-time 5 -w '\n%{http_code}' http://127.0.0.1:8766/healthz 2>&1) || rc=$?
    status=${out##*$'\n'} body=${out%$'\n'*}
    if ((rc != 0)) || [[ ! $status =~ ^[0-9]{3}$ ]] || ! jq -e 'type == "object"' <<<"$body" >/dev/null 2>&1; then
      error=${out:-kubectl exec exited $rc} status=0 body=null
    fi
    warned=false
    [ -z "$(server_log_lines "$pod" "$OUTBOX_NO_FAST_BATCH_LINE" || true)" ] || warned=true
    records=$(jq -c --arg p "$pod" --argjson s "$status" --argjson b "$body" --arg e "$error" --argjson w "$warned" \
      '. + [{pod: $p, status: $s, healthz: $b, error: (if $e == "" then null else $e end), no_fast_batch_line: $w}]' <<<"$records")
  done < <(replay_dispatch_pods)
  # shellcheck disable=SC2016 # $w, $line and $pods are jq's variables
  jq -n --argjson pods "$records" --argjson w "${window:-null}" --arg line "$OUTBOX_NO_FAST_BATCH_LINE" '
    def runs_no_outbox: (.healthz // {}) | .outbox_publisher == false
      and has("outbox_inbox") and .outbox_inbox == null and has("outbox_one_at_a_time") and .outbox_one_at_a_time == null;
    {lane_window: $w, checked: ($w != null), pods: $pods,
     problems: (if $w == null then null else [$pods[] | . as $p | runs_no_outbox as $silent | [
       (if .healthz == null then "no answer (\(.error))" else
         (if .status != 200 or .healthz.ok != true then "answered \(.status) with ok \(.healthz.ok | tojson)" else empty end),
         (if $silent then empty elif .healthz.outbox_inbox != "confirmed" then "outbox_inbox \(.healthz.outbox_inbox | tojson)" else empty end),
         (if $silent then empty elif (.healthz | has("outbox_one_at_a_time") | not) then "no outbox_one_at_a_time (a build older than the field)"
          elif .healthz.outbox_one_at_a_time != ($w == 1) then "outbox_one_at_a_time \(.healthz.outbox_one_at_a_time | tojson)" else empty end) end),
       (if $w > 1 and .no_fast_batch_line then "its log holds \"\($line)\"" else empty end)
     ] | select(length > 0) | "\($p.pod): \(join(", "))"]
       + (if any($pods[]; runs_no_outbox | not) then [] else ["no Dispatch pod runs an outbox"] end) end)}' >"$dir/$OUTBOX_HEALTHZ_FILE" ||
    die "replay-mix $name: writing $OUTBOX_HEALTHZ_FILE, each Dispatch pod's /healthz before any load, failed"
  runner_put "$dir/$OUTBOX_HEALTHZ_FILE" "/work/steps/$name/$OUTBOX_HEALTHZ_FILE"
  # shellcheck disable=SC2016 # $f is jq's variable
  note "replay-mix $name: each Dispatch pod's /healthz before any load: $(jq -r 'def field($f): (.healthz // {}) | if has($f) then .[$f] | tojson else "absent" end;
    [.pods[] | "\(.pod) \(.status) outbox_inbox \(field("outbox_inbox")) outbox_one_at_a_time \(field("outbox_one_at_a_time"))\(if .no_fast_batch_line then ", its log holds the no-fast-batch line" else "" end)"] | join("; ")' "$dir/$OUTBOX_HEALTHZ_FILE")"
  if [ -z "$window" ]; then
    note "replay-mix $name: the run set no --outbox-lane-window, so the outbox's pre-window check stops nothing and $OUTBOX_HEALTHZ_FILE reports what it read"
    return 0
  fi
  local one_at_a_time=false rule=""
  ((window != 1)) || one_at_a_time=true
  ((window == 1)) || rule=", and its log hold no \"$OUTBOX_NO_FAST_BATCH_LINE\""
  problems=$(jq -r '.problems | join("; ")' "$dir/$OUTBOX_HEALTHZ_FILE")
  [ -z "$problems" ] ||
    die "replay-mix $name: the outbox's pre-window check stopped the run before any load: at DISPATCH_OUTBOX_LANE_WINDOW $window each Dispatch pod's /healthz must answer 200 with ok true and, on each pod that runs an outbox, at least one, outbox_inbox \"confirmed\" and outbox_one_at_a_time $one_at_a_time$rule, and it read $problems ($OUTBOX_HEALTHZ_FILE)"
  note "replay-mix $name: the outbox's pre-window check at DISPATCH_OUTBOX_LANE_WINDOW $window passed on every Dispatch pod"
}

outbox_watch_round() {
  local dir=$1 at pod out rows
  at=$(now)
  rows=$(while IFS= read -r pod; do
    [ -n "$pod" ] || continue
    if out=$(kube_read exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/metrics 2>&1); then
      awk -v at="$at" -v pod="$pod" "$OUTBOX_SERIES_AWK" <<<"$out"
    else
      jq -cn --argjson at "$at" --arg pod "$pod" --arg e "$out" '{at: $at, pod: $pod, error: ($e | .[-300:])}'
    fi
  done < <(replay_dispatch_pods 2>/dev/null))
  if [ "$(state '.database // "incluster"')" = incluster ] && ! jq -se 'any(.[]; .oldest_unsent_seconds | type == "number")' <<<"$rows" >/dev/null 2>&1; then
    rows+=${rows:+$'\n'}$(outbox_age_row "$at")
  fi
  [ -z "$rows" ] || printf '%s\n' "$rows" >>"$dir/$OUTBOX_WATCH_FILE"
}

outbox_age_row() {
  local out
  if out=$(kube_read exec "${P}postgres-0" -c postgres -- "${PG_POD_PSQL[@]}" -d dispatch -v ON_ERROR_STOP=1 ${SOURCE_DATA:+-v VERBOSITY=verbose} -qAt \
    -c "set statement_timeout = '${OUTBOX_AGE_SECONDS}s'" -c "$OUTBOX_AGE_SQL" 2>&1) && [[ $out =~ ^([0-9]+)\|([0-9]+)$ ]]; then
    printf '{"at":%s,"pod":"%s","oldest_unsent_seconds":%s,"sent":null,"events_updated":%s,"windows":{}}\n' "$1" "${P}postgres-0" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}"
  else
    [ -z "$SOURCE_DATA" ] || out="class $(failure_class <<<"$out")"
    jq -cn --argjson at "$1" --arg p "${P}postgres-0" --arg e "$out" '{at: $at, pod: $p, error: ($e | .[-300:])}'
  fi
}

outbox_watch() {
  local name=$1 dir=$2
  trap 'OUTBOX_WATCH_TERM=1' TERM
  while [ -z "$OUTBOX_WATCH_TERM" ]; do
    outbox_watch_round "$dir"
    [ -n "$OUTBOX_WATCH_TERM" ] || outbox_stall_check "$name" "$dir"
    [ -z "$OUTBOX_WATCH_TERM" ] || break
    sleep "$OUTBOX_WATCH_SECONDS" &
    wait "$!" || kill "$!" 2>/dev/null || true
  done
  exit 143
}

outbox_watch_start() {
  local name=$1 dir=$2
  : >"$dir/$OUTBOX_WATCH_FILE"
  note "replay-mix $name: reading each Dispatch pod's outbox series (oldest unsent, sends, lane runs) every $OUTBOX_WATCH_SECONDS s into $OUTBOX_WATCH_FILE, from before any load to the window's end; once a run, a read that finds the outbox standing still ($OUTBOX_STALL_SECONDS s) sends each Dispatch pod's envoy-dispatch SIGQUIT for its goroutines"
  OUTBOX_WATCH_NAME=$name OUTBOX_WATCH_DIR=$dir
  outbox_watch "$name" "$dir" &
  OUTBOX_WATCH_PID=$!
}

outbox_watch_cancel() {
  [ -n "${OUTBOX_WATCH_PID:-}" ] || return 0
  kill -TERM "$OUTBOX_WATCH_PID" 2>/dev/null || true
  wait "$OUTBOX_WATCH_PID" 2>/dev/null || true
  OUTBOX_WATCH_PID=""
}

outbox_watch_stop() {
  local name=$1 dir=$2
  outbox_watch_cancel
  outbox_watch_round "$dir"
  outbox_stall_check "$name" "$dir"
  runner_put "$dir/$OUTBOX_WATCH_FILE" "/work/steps/$name/$OUTBOX_WATCH_FILE"
}

outbox_watch_end() {
  [ -n "${OUTBOX_WATCH_PID:-}" ] || return 0
  outbox_watch_cancel
  outbox_watch_round "$OUTBOX_WATCH_DIR" || true
  outbox_stall_check "$OUTBOX_WATCH_NAME" "$OUTBOX_WATCH_DIR"
}

outbox_stall() {
  # shellcheck disable=SC2016 # $long, $rounds, $last, $moved and $since are jq's variables
  jq -sc --argjson long "$OUTBOX_STALL_SECONDS" '
    [group_by(.at)[] | {at: .[0].at, unsent: ([.[].oldest_unsent_seconds | numbers] | max),
      sends: ([.[] | . + {sent: (.sent // .events_updated)} | select(.sent | type == "number")]
        | {sent: (map(.sent) | add), pods: (map(.pod) | sort)})}] as $rounds
    | ($rounds | last) as $last
    | select($last != null and $last.unsent != null and $last.unsent >= $long and $last.sends.sent != null)
    | ($rounds | map(.sends != $last.sends) | rindex(true)) as $moved
    | (if $moved == null then $rounds[0].at else $rounds[$moved + 1].at end) as $since
    | select($last.at - $since >= $long)
    | {oldest_unsent_seconds: $last.unsent, sent: $last.sends.sent, unchanged_since: $since, at: $last.at}' "$1/$OUTBOX_WATCH_FILE"
}

outbox_stall_check() {
  local name=$1 dir=$2 why
  [ ! -e "$RUN_DIR/$OUTBOX_DUMP_DONE" ] || return 0
  why=$(outbox_stall "$dir" 2>/dev/null) || return 0
  [ -z "$why" ] || outbox_dump "$name" "$dir" "$why"
}

outbox_holder() {
  local pod
  while IFS= read -r pod; do
    [ -n "$pod" ] || continue
    server_log_lines "$pod" ' the publisher hold"' | awk -v pod="$pod" -v re="$OUTBOX_HOLD_RE" '
      $0 ~ re {
        stamp = $1; sub(/Z$/, "", stamp); frac = ""
        if (index(stamp, ".")) { frac = substr(stamp, index(stamp, ".") + 1); stamp = substr(stamp, 1, index(stamp, ".") - 1) }
        newest = stamp "." substr(frac "000000000", 1, 9)
        took = $0 ~ /took the publisher hold/
        instance = "-"
        if (match($0, / instance=("[^"]*"|[^ ]+)/)) { instance = substr($0, RSTART + 10, RLENGTH - 10); gsub(/"/, "", instance) }
      }
      END { if (took) print newest, pod, instance }' || true
  done < <(replay_dispatch_pods 2>/dev/null) | sort | tail -n 1 | awk '{ print $2, ($3 == "-" ? "" : $3) }'
}

outbox_restart_count() {
  jq -r --arg p "$2" '[.items[] | select(.metadata.name == $p) | .status.containerStatuses[]? | select(.name == "envoy-dispatch") | .restartCount][0] // 0' <<<"$1"
}

outbox_dispatch_listing() {
  kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json 2>/dev/null || echo '{"items":[]}'
}

outbox_dump() {
  local name=$1 dir=$2 why=$3 holder="" instance="" pod role at sent listing deadline file what started
  local pods=() order=() records='[]'
  local -A before=() log=()
  printf '%s\n' "$name" >"$RUN_DIR/$OUTBOX_DUMP_DONE"
  read -r holder instance < <(outbox_holder) || true
  mapfile -t pods < <(replay_dispatch_pods 2>/dev/null)
  for pod in "${pods[@]}"; do [ -z "$pod" ] || [ "$pod" = "$holder" ] || order+=("$pod"); done
  [ -z "$holder" ] || order+=("$holder")
  note "replay-mix $name: the outbox stands still ($(jq -r '"its oldest unsent event \(.oldest_unsent_seconds) s old and its sends, or its updates of events where no pod serves the series, unchanged at \(.sent) since \(.unchanged_since | todate)"' <<<"$why")), so each Dispatch pod's envoy-dispatch is sent SIGQUIT for its goroutines, standbys first and the holder last (${holder:-none: no pod log names one})"
  listing=$(outbox_dispatch_listing)
  for pod in "${order[@]}"; do
    before[$pod]=$(outbox_restart_count "$listing" "$pod")
    role=standby
    [ "$pod" != "$holder" ] || role=holder
    at=$(utc_now) sent=false what="kubectl exec failed, so it was not sent"
    # The server's start names the directory of its log; server-log-read prints the newest start alone, which
    # is the next one once the dump has ended this server.
    if started=$(kube exec "$pod" -c envoy-dispatch -- sh -c 'ls /var/run/server-log | sort -n | tail -n 1 && kill -QUIT 1' 2>/dev/null); then sent=true what=sent; fi
    log[$pod]=/var/run/server-log/$started
    note "replay-mix $name: SIGQUIT to $pod's envoy-dispatch, the $role, at $at: $what"
    # shellcheck disable=SC2016 # $p, $r, $a and $s are jq's variables
    records=$(jq -c --arg p "$pod" --arg r "$role" --arg a "$at" --argjson s "$sent" '. + [{pod: $p, role: $r, at: $a, sent: $s, log: null}]' <<<"$records")
  done
  deadline=$(($(now) + OUTBOX_DUMP_WAIT_SECONDS))
  for pod in "${order[@]}"; do
    # shellcheck disable=SC2016 # $p is jq's variable
    jq -e --arg p "$pod" 'any(.[]; .pod == $p and .sent)' <<<"$records" >/dev/null || continue
    what="dumped container"
    while :; do
      listing=$(outbox_dispatch_listing)
      (($(outbox_restart_count "$listing" "$pod") <= ${before[$pod]})) || break
      (($(now) < deadline)) || {
        what="container, which did not restart within $OUTBOX_DUMP_WAIT_SECONDS s"
        break
      }
      sleep "$OUTBOX_DUMP_POLL_SECONDS"
    done
    file=goroutines-$pod.log
    # shellcheck disable=SC2016 # $1 and $2 are the pod's sh's
    if kube_read exec "$pod" -c envoy-dispatch -- sh -c 'cat -- $(ls -- "$1"/*.log | tail -n 2) | tail -c "$2"' sh "${log[$pod]}" "$OUTBOX_DUMP_BYTES" >"$dir/$file" 2>/dev/null && [ -s "$dir/$file" ] &&
      (runner_put "$dir/$file" "/work/steps/$name/$file"); then
      # shellcheck disable=SC2016 # $p and $f are jq's variables
      records=$(jq -c --arg p "$pod" --arg f "$file" 'map(if .pod == $p then .log = $f else . end)' <<<"$records")
      note "replay-mix $name: $pod's log of its $what is $dir/$file"
    else
      rm -f -- "$dir/$file"
      note "replay-mix $name: $pod's log of its $what could not be read or put into the runner, so the report names none"
    fi
  done
  # shellcheck disable=SC2016 # $why, $pods, $h and $i are jq's variables
  if jq -n --argjson why "$why" --argjson pods "$records" --arg h "$holder" --arg i "$instance" \
    '{why: $why, holder: (if $h == "" then null else {pod: $h, instance: (if $i == "" then null else $i end)} end), pods: $pods}' >"$dir/$OUTBOX_DUMP_FILE" &&
    (runner_put "$dir/$OUTBOX_DUMP_FILE" "/work/steps/$name/$OUTBOX_DUMP_FILE"); then
    note "replay-mix $name: the dump of ${#order[@]} Dispatch pods is in $dir/$OUTBOX_DUMP_FILE"
  else
    note "replay-mix $name: writing $OUTBOX_DUMP_FILE into the runner failed, so the report finds no dump"
  fi
}

attribution_passes_read() {
  local name=$1 script
  note "replay-mix $name: reading the window's attribution passes from the copy (loadgen attribution-passes)"
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  script=$(printf '%s\n/work/loadgen attribution-passes -pg-file "$f" -step %s\n' "$COPY_DSN_ENV_PREFIX" "/work/steps/$name")
  runner_exec -i sh -c "$script" sh ||
    note "replay-mix $name: loadgen attribution-passes wrote no $ATTRIBUTION_PASSES_FILE; the judge finds the attribution part unmeasured"
}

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
  jq --slurpfile s "$STATE" '. + ($s[0].images | {listener, "dispatch-listener": .dispatch, nats})' <<<"$images" >"$dir/images.json" ||
    die "replay-mix $name: writing the run's images into $dir/images.json failed"
  runner_put "$dir/images.json" "/work/steps/$name/images.json"
  note "replay-mix $name: reading the fleet's processes from the copy (loadgen fleet-peers) into fleet.json"
  # shellcheck disable=SC2016 # $f is the runner's sh variable, composed from its secretKeyRef env
  script=$(printf '%s\n/work/loadgen fleet-peers -pg-file "$f" -images %s -out %s\n' \
    "$COPY_DSN_ENV_PREFIX" "/work/steps/$name/images.json" "/work/steps/$name/fleet.json")
  runner_exec -i sh -c "$script" sh ||
    note "replay-mix $name: loadgen fleet-peers failed; the report carries no fleet section"
}

tree_fill_read() {
  local script
  # shellcheck disable=SC2016 # $f is the runner's sh variable, composed from its secretKeyRef env
  script=$(printf '%s\n/work/loadgen tree-fill -pg-file "$f"\n' "$COPY_DSN_ENV_PREFIX")
  runner_exec -i sh -c "$script" sh
}

tree_fill_last_line() {
  local since=$1 pod
  while IFS='|' read -r pod _; do
    [ -z "$pod" ] || server_log_lines "$pod" 'msg="dispatch: display tree fill' -since-time="$since" || true
  done < <(replay_dispatch_pods) | sort | tail -n 1
}

copy_ready_from() {
  # shellcheck disable=SC2016 # $base and $k are jq's variables
  jq -r --arg base "$1" 'first(("ready_at", (if $base == "" then empty else "finished_at" end)) as $k | select((.[$k] // "") != "") | "\($k) \(.[$k])")' "${@:2}"
}

copy_ready_named() {
  local named
  named=$(copy_ready_from "${3:-}" "$2" 2>/dev/null) && [ -n "$named" ] && date -u -d "${named#* }" +%s >/dev/null 2>&1 ||
    die "$1: the copy's record $2 names no ready_at${3:+ and no finished_at}, the time from which the wait for the display tree fill has its default bound; give --tree-fill-wait D. No server was started"
}

tree_fill_bound() {
  local name=$1 duration=$2 t0=$3 copy ready ready_s slack
  slack=$((TREE_FILL_SLACK_SECONDS + $(replay_warmup_over)))
  if [ -n "${OPT[tree-fill-wait]+set}" ]; then
    TREE_FILL_BOUND=$(go_duration_seconds "${OPT[tree-fill-wait]}") || die "replay-mix $name: --tree-fill-wait '${OPT[tree-fill-wait]}' is not a Go duration"
    TREE_FILL_BOUND=${TREE_FILL_BOUND%.*}
    return 0
  fi
  copy=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json") ||
    die "replay-mix $name: reading $COPY_DIR/copy.json in the runner failed, so the wait for the display tree fill has no default bound; give --tree-fill-wait"
  ready=$(copy_ready_from "$REPLAY_BASE_BUILD" <<<"$copy" 2>/dev/null)
  [ -n "$ready" ] && ready_s=$(date -u -d "${ready#* }" +%s 2>/dev/null) ||
    die "replay-mix $name: $COPY_DIR/copy.json holds no ready_at${REPLAY_BASE_BUILD:+ or finished_at} time, so the wait for the display tree fill has no default bound (the copy's ready time + 24 h - --duration - the slack); give --tree-fill-wait"
  [ -z "${OPT[background-multiple]:-}" ] || slack=$((slack + $(duration_seconds "${OPT[phase-duration]}")))
  TREE_FILL_BOUND=$((ready_s + 86400 - $(duration_seconds "$duration") - slack - t0))
  ((TREE_FILL_BOUND > 0)) || TREE_FILL_BOUND=0
  note "replay-mix $name: the wait for the display tree fill is bounded at $TREE_FILL_BOUND s: the copy's $ready + 24 h, less the window's $duration and $slack s for the steps after the wait"
}

replay_tree_fill_wait() {
  local name=$1 dir=$2 duration=$3 t0 since answer line ended="" left="" rate="" version="" waited record
  TREE_FILL_BOUND=""
  t0=$(now)
  since=$(date -u -d "@$((t0 - TREE_FILL_LOG_SINCE_SECONDS))" +%Y-%m-%dT%H:%M:%SZ)
  note "replay-mix $name: waiting for the copy's display tree fill to finish before the window (loadgen tree-fill and the Dispatch pods' logs, every $TREE_FILL_POLL_SECONDS s)"
  while :; do
    answer=$(tree_fill_read 2>/dev/null) || {
      note "replay-mix $name: loadgen tree-fill failed, so this poll reads the fill from the Dispatch pods' logs alone"
      answer=""
    }
    if [ "$(jq -r '.done // false' <<<"$answer" 2>/dev/null)" = true ]; then
      ended=finished left=0 version=$(jq -r '.version // empty' <<<"$answer")
      break
    fi
    if [ -n "$(jq -r '.unmeasured // empty' <<<"$answer" 2>/dev/null)" ]; then
      ended=none
      note "replay-mix $name: no display tree fill to wait for: $(jq -r .unmeasured <<<"$answer")"
      break
    fi
    version=$(jq -r '.version // empty' <<<"$answer" 2>/dev/null) || version=""
    line=$(tree_fill_last_line "$since")
    if [[ $line == *'msg="dispatch: display tree fill" '* && $line == *' finished=true'* ]]; then
      ended=finished left=0
      break
    fi
    [[ ! $line =~ \ rows_left=([0-9]+) ]] || left=${BASH_REMATCH[1]}
    [[ ! $line =~ \ rows_per_second=([0-9.e+-]+) ]] || rate=${BASH_REMATCH[1]}
    [ -n "$TREE_FILL_BOUND" ] || tree_fill_bound "$name" "$duration" "$t0"
    waited=$(($(now) - t0))
    if ((waited >= TREE_FILL_BOUND)); then
      ended=bound
      break
    fi
    note "replay-mix $name: the display tree fill${version:+ of version $version} has ${left:-an unknown number of} rows left${rate:+ at $rate rows/s}; waited $waited s of $TREE_FILL_BOUND s"
    sleep "$TREE_FILL_POLL_SECONDS"
  done
  waited=$(($(now) - t0))
  record=$(jq -nc --arg e "$ended" --argjson w "$waited" --arg b "$TREE_FILL_BOUND" --arg l "$left" --arg v "$version" '
    def num: if . == "" then null else tonumber end;
    {ended: $e, waited_seconds: $w, bound_seconds: ($b | num), rows_left: ($l | num), version: ($v | num)}') ||
    die "replay-mix $name: writing the wait for the display tree fill's record failed"
  printf '%s\n' "$record" >"$dir/$TREE_FILL_WAIT_FILE" || die "replay-mix $name: writing $dir/$TREE_FILL_WAIT_FILE failed"
  runner_put "$dir/$TREE_FILL_WAIT_FILE" "/work/steps/$name/$TREE_FILL_WAIT_FILE" ||
    die "replay-mix $name: putting $TREE_FILL_WAIT_FILE into the runner's step failed"
  # shellcheck disable=SC2016 # $n and $r are jq's
  state_set '.tree_fill_waits[$n] = $r' --arg n "$name" --argjson r "$record"
  case $ended in
    finished) note "replay-mix $name: the display tree fill is done after $waited s; the window starts warm" ;;
    bound) note "replay-mix $name: the wait for the display tree fill reached its $TREE_FILL_BOUND s bound with ${left:-an unknown number of} rows left; the run starts anyway" ;;
  esac
}

replay_mix_run() {
  local name=$1 mix=$2 rate=$3 sess=$4 hour=$5 duration=$6 probe=$7
  local dir=$RUN_DIR/steps/$name base phase_mix phase_hour=$hour fewer=""
  base=$(mix_step_name "$mix")
  phase_mix=/work/steps/$name/$base
  local schedule=${OPT[schedule]:-} schedule_path="" plan=${OPT[plan]:-} plan_path="" visibility=public
  [ -z "$probe" ] || visibility=private
  [ ! -e "$dir" ] || die "$dir exists: name another replay-mix, or remove it"
  replay_mix_hooks_check
  local claim claim_bytes fake_latency layout legion_answer values v warmup
  warmup=$(replay_warmup_seconds)
  values=$(jq -r --argjson d "$HUB_CLAIM_DEFAULT_GI" '(.hub_claim_gi // $d), (.hub_claim_bytes // ""), (if .github_fake then .github_fake.latency else "" end),
    (.layout // "all"), (if .stub_legion then .stub_legion.answer_time else "" end)' "$STATE") || die "replay-mix $name: reading the hub's claim from $STATE failed"
  mapfile -t v <<<"$values"
  claim=${v[0]} claim_bytes=${v[1]:-} fake_latency=${v[2]:-} layout=${v[3]:-} legion_answer=${v[4]:-}
  hub_claim_inputs
  hub_claim_size
  [ -n "$claim_bytes" ] || ((HUB_NEED_GI <= claim)) ||
    die "replay-mix $name: run $RUN's hub claims are ${claim}Gi each, and $HUB_NEED_WORDS; nothing was started. Shorten --phase-duration, --duration or --warmup, or bring the copy up with tenfold, which sizes the claims from them"
  ensure_daemons
  [ -n "$(find_pod dispatch || true)" ] ||
    die "replay-mix: no running Dispatch pod; cluster.sh copy (or start --reuse-copy) must bring the copy up first"
  if [ -n "${OPT[merges-per-day]:-}" ] && [ -z "$fake_latency" ]; then
    die "replay-mix: --merges-per-day merges the open heads the GitHub fake's run seeded (seeded-heads.json), and run $RUN names no --github-fake"
  fi
  if [ "$layout" != all ] && [ -n "${OPT[fleet]:-}${OPT[rollback-after-ddl]:-}" ]; then
    die "replay-mix: --fleet and --rollback-after-ddl run a build as one Deployment of every role, and run $RUN has layout $layout; bring the copy up with --layout all for them"
  fi
  if [ -n "${OPT[background-multiple]:-}" ] && [ "$layout" != split ]; then
    die "replay-mix: --background-multiple runs the pre-window phase, whose step 2 stops the worker role alone, and run $RUN has layout $layout; bring the copy up with --layout split"
  fi
  local load=false copy_multiple copy_source
  [ -z "${OPT[background-multiple]:-}" ] || load=true
  webhook_rates_needed replay-mix "$fake_latency" "$load" "run $RUN"
  forward_merge_needed replay-mix "$mix" "$fake_latency" "run $RUN"
  [ -n "$legion_answer" ] ||
    die "replay-mix: run $RUN was brought up with no --legion-sample, and a replay of production's day runs its Legion daemons' stand-in on it, since that day's whole reads and state events are in it; bring the copy up with up --legion-sample FILE"
  named_days_check "$mix"
  if [ -n "${OPT[background-multiple]:-}" ]; then
    copy_multiple=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er '.multiple | numbers') ||
      die "replay-mix: reading the copy's multiple from $COPY_DIR/copy.json in the runner failed, so --background-multiple cannot be held to it; nothing was started"
    background_multiple_fits replay-mix "$copy_multiple" "$COPY_DIR/copy.json in the runner"
  fi
  copy_source=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er '.source.kind | strings') ||
    die "replay-mix: reading the copy's source from $COPY_DIR/copy.json in the runner failed; nothing was started"
  REPLAY_COPY_SOURCE=$copy_source
  [ -z "$REPLAY_NO_WORKER" ] || [ "$copy_source" != seed ] ||
    die "replay-mix $name: run $RUN's copy is of a seed, whose window reads the worker's attribution pass, so --worker-replicas 0 is not for it; nothing was started"
  if [ "$copy_source" = seed ] && { [ -z "${OPT[merges-per-day]:-}" ] || [ -z "$fake_latency" ]; }; then
    die "replay-mix: run $RUN's copy is of a seed, so its run stages stored pull requests for delivery reconcile's attribution pass, which runs only on a copy with delivery settings and a GitHub App: give --merges-per-day (which gives the copy its delivery settings) on a copy brought up with --github-fake; nothing was started"
  fi
  ci_lane_run_check
  stub_embed_reuse_check "$name"
  if [ -n "${OPT[schedule]:-}${OPT[plan]:-}${OPT[search-header]:-}$REPLAY_MEAN_RATE" ]; then
    local copy_record=$RUN_DIR/tmp/replay-mix-$name-copy.json
    kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" >"$copy_record" ||
      die "replay-mix: reading the copy's record $COPY_DIR/copy.json from the runner failed, so loadgen cannot check the replay's plan or --plan against it; nothing was started"
    replay_mix_load_check replay-mix "$LOADGEN" "$copy_record"
  fi
  production_copy_check "replay-mix $name"
  put_loadgen
  copy_visibility_check "replay-mix $name" "$visibility" "nothing was started" ""
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  ! state_is '.meaning_fill_held // false' ||
    REPORT_NOTES+=("the fill of meaning_vectors was held from the run's start (--hold-meaning-fill), so the server built no meaning graph during the load")
  ! state_is '.scrub_rules.accepted != null' ||
    REPORT_NOTES+=("$(state '"the copy was scrubbed by the privacy rules \(.scrub_rules.accepted), which --accept-scrub-rules named, and not by this load test\u0027s own, \(.scrub_rules.own)"')")
  # shellcheck disable=SC2016 # $ARGS and $n are jq's
  state_set '.report_notes = $n' --argjson n "$(jq -nc '$ARGS.positional' --args ${REPORT_NOTES[@]+"${REPORT_NOTES[@]}"})"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/replay-mix"
  REPLAY_LOG_PIDS=() REPLAY_LOG_SEEN=" "
  note "replay-mix $name: mix ${base}, rate-multiple $rate, session-multiple $sess${OPT[share]:+, share ${OPT[share]}}, mix-hour $hour${REPLAY_MEAN_RATE:+ at its mean rate, with no schedule}, warm-up $warmup s, window $duration${probe:+, probe $probe}"
  [ -z "${OPT[webhook-no-record]:-}" ] ||
    note "replay-mix $name: no webhook sender runs, in the pre-window phase or the window, since the named day holds no delivery to production's listener: ${OPT[webhook-no-record]}"
  ci_lane_setup "$name" "$dir"

  mapfile -t REPLAY_DISPATCH_DEPLOYMENTS < <(dispatch_replicas | cut -d' ' -f1)

  note "replay-mix $name: applying the headless Service dispatch-pods so the sampler reaches each Dispatch process"
  apply_manifest dispatch-pods.yaml

  runner_exec mkdir -p "/work/steps/$name" || die "replay-mix: mkdir /work/steps/$name in the runner failed"
  # shellcheck disable=SC2016
  runner_exec sh -c 'printf "%s\n" "$1" >/work/steps/current' sh "$name" || die "replay-mix $name: writing /work/steps/current in the runner failed"
  runner_put "$mix" "/work/steps/$name/$base"
  if [ -n "${OPT[phase-mix]:-}" ]; then
    phase_mix=/work/steps/$name/phase-mix/${OPT[phase-mix]##*/}
    phase_hour=$(mix_hour "$mix")
    runner_exec mkdir -p "/work/steps/$name/phase-mix" || die "replay-mix: mkdir /work/steps/$name/phase-mix in the runner failed"
    runner_put "${OPT[phase-mix]}" "$phase_mix"
  fi
  local staged
  for staged in ${REPLAY_STEP_FILES[@]+"${REPLAY_STEP_FILES[@]}"}; do runner_put "$staged" "/work/steps/$name/${staged##*/}"; done
  [ -z "${OPT[mix-top-up]:-}" ] || runner_put "${OPT[mix-top-up]}" "/work/steps/$name/mix-top-up-${OPT[mix-top-up]##*/}"
  [ -z "${OPT[mix-items]:-}" ] || runner_put_private "${OPT[mix-items]}" "/work/steps/$name/mix-items-${OPT[mix-items]##*/}"
  [ -z "${OPT[agent-sessions]:-}" ] || runner_put "${OPT[agent-sessions]}" "/work/steps/$name/agent-sessions-of-the-hour.json"
  [ -z "${OPT[search-profile]:-}" ] || runner_put "${OPT[search-profile]}" "/work/steps/$name/search-profile-${OPT[search-profile]##*/}"
  if [ -n "$schedule" ]; then
    schedule_path=/work/steps/$name/schedule/${schedule##*/}
    runner_exec mkdir -p "/work/steps/$name/schedule" || die "replay-mix: mkdir /work/steps/$name/schedule in the runner failed"
    runner_put "$schedule" "$schedule_path"
  fi
  if [ -n "$plan" ]; then
    plan_path=/work/steps/$name/plan/${plan##*/}
    runner_exec mkdir -p "/work/steps/$name/plan" || die "replay-mix: mkdir /work/steps/$name/plan in the runner failed"
    runner_put "$plan" "$plan_path"
  fi
  [ -z "${OPT[webhook-rates]:-}" ] || runner_put "${OPT[webhook-rates]}" "/work/steps/$name/webhook-rates.json"
  [ -n "$REPLAY_BASE_BUILD" ] || [ -z "${OPT[graph-kinds]:-}" ] || runner_put "${OPT[graph-kinds]}" "/work/steps/$name/graph-kinds.json"
  [ -z "${OPT[background-base]:-}" ] || runner_put "${OPT[background-base]}" "/work/steps/$name/$BACKGROUND_BASE_FILE"
  [ -z "${OPT[production-peak]:-}" ] || runner_put "${OPT[production-peak]}" "/work/steps/$name/production-peak.json"
  db_readings_put "$name"
  [ -z "${OPT[embed-query-delays]:-}" ] || runner_put "${OPT[embed-query-delays]}" "/work/steps/$name/query-delays.txt"
  replay_credentials_prepare "$name"
  delivery_settings_give "$name"

  ! mix_registers_fewer "$mix" || fewer=fewer
  session_list_start "$name" "/work/steps/$name/$base" "$sess" "$hour" "$fewer"
  access_accounts_give "$name" "$mix"
  stub_embed_start "$name"
  [ -z "${OPT[fleet]:-}" ] || replay_mix_fleet_up "$name"
  stub_embed_resolves "replay-mix $name"
  pg_settings_check
  replay_outbox_healthz "$name" "$dir"
  [ -n "$REPLAY_NO_WORKER" ] || outbox_watch_start "$name" "$dir"
  file_store_rewrite "$name"
  replay_tree_fill_wait "$name" "$dir" "$duration"
  stub_legion_start "$name" "$rate"
  [ -z "$fake_latency" ] || replay_pr_subscribers_start "$name"
  [ -z "${OPT[background-multiple]:-}" ] || replay_prewindow "$name" "$phase_mix" "$phase_hour" "$copy_source"
  if [ -n "$REPLAY_NO_WORKER" ]; then
    note "replay-mix $name: --worker-replicas 0: scaling $DISPATCH_WORKER to 0 before the load, so no worker runs in this window"
    scale_to "$DISPATCH_WORKER" 0
  fi

  replay_mix_hooks "$name"
  if [ -n "$REPLAY_GRAPHS_WARM" ]; then
    replay_graphs_warm "$name"
    if [ -n "$REPLAY_VOID$REPLAY_LATE" ]; then
      outbox_watch_end
      return 0
    fi
  fi
  [ "$name" != "$ROUND_TRIP_STEP" ] || shape_round_trip "$ROUND_TRIP_BEFORE_FILE" "before the measured load"

  [ -n "${OPT[background-multiple]:-}" ] || replay_background "$name" start
  replay_listing "$name"
  replay_bus_stream "$name" "$dir"
  ci_lane_window "$name" "$dir"

  replay_logs_follow "$name" "$dir"

  note "replay-mix $name: starting the per-process sampler (loadgen scrape-processes)"
  runner_start "scrape-$name" /work/loadgen scrape-processes \
    -targets "${P}dispatch-pods.$NS.svc:$REPLAY_METRICS_PORT" -interval "${REPLAY_SCRAPE_INTERVAL}s" \
    -pods "/work/steps/$name/pods.json" -meta "/work/steps/$name/meta.json" -out "/work/steps/$name/envoy-processes.jsonl"
  if [ -n "${OPT[search-profile]:-}" ]; then
    endpoints "search-prepare-$name"
    local search_prepare_args=()
    [ -z "${OPT[search-replace-missing]+set}" ] || search_prepare_args+=(-replace-missing)
    runner_start -C "$JOB_SECRETS" "search-prepare-$name" /work/loadgen search-prepare \
      -profile "/work/steps/$name/search-profile-${OPT[search-profile]##*/}" -copy "$COPY_DIR/copy.json" \
      -pg-file "$JOB_SECRETS/pg-url" -out /work/search-pools.json -plan-dir "/work/steps/$name" ${search_prepare_args[@]+"${search_prepare_args[@]}"}
    local search_prepare_rc line
    search_prepare_rc=$(runner_wait "search-prepare-$name" 2800 "$dir")
    [ "$search_prepare_rc" = 0 ] || die "replay-mix $name: loadgen search-prepare ended with $search_prepare_rc, so no load was started"
    while IFS= read -r line; do note "replay-mix $name: search text before any load: ${line#*search text before any load: }"; done < <(grep -F 'search text before any load: ' "$dir/search-prepare-$name.log" || true)
  fi
  REPLAY_WARMUP_FROM=""
  endpoints "pg-$name"
  local pg_secrets=$JOB_SECRETS pg_args=() bound
  if [ -z "$REPLAY_BASE_BUILD" ] && ((${#GRAPH_BOUNDS[@]} > 0)); then
    pg_args=(-meaning-graphs)
    for bound in "${GRAPH_BOUNDS[@]}"; do pg_args+=(-bound "$bound"); done
    pg_args+=(-graph-kinds "/work/steps/$name/graph-kinds.json")
  elif [ -z "$REPLAY_BASE_BUILD" ]; then
    replay_meaning_graphs_unread "$name"
  fi
  if [ -n "${OPT[hot-set-relations]:-}" ]; then
    runner_put "${OPT[hot-set-relations]}" "/work/steps/$name/hot-set-relations.txt"
    pg_args+=(-hot-set-relations "/work/steps/$name/hot-set-relations.txt")
  fi
  [ "$name" != "$AFTER_HOUR_STEP" ] || [ -z "$AFTER_HOUR_BOUND_S" ] || pg_args+=(-queue-count-out "/work/steps/$name/$QUEUE_COUNT_FILE")
  note "replay-mix $name: starting loadgen pg-statements at the window's start"
  runner_start -C "$pg_secrets" "pg-$name" \
    /work/loadgen pg-statements -step "/work/steps/$name" -meta "/work/steps/$name/meta.json" -pg-file "$pg_secrets/pg-url" ${pg_args[@]+"${pg_args[@]}"} \
    ${DB_READING_ARGS[@]+"${DB_READING_ARGS[@]}"}

  endpoints "replay-mix-$name"
  local probe_args=() run_seconds step_parts=pod_restarts,pg_statements,hub_store,layout,background,stand_ins,bus_stream,ci_lane,outbox warmup_end=() window_end=() full_minute_s=0 neighbour=()
  [ -z "$REPLAY_NO_WORKER" ] || step_parts=${step_parts%,outbox}
  [ -z "$REPLAY_WARMUP_END_FILE" ] || warmup_end=(-warmup-min "$REPLAY_WARMUP_MIN" -warmup-end-file "$REPLAY_WARMUP_END_FILE")
  [ -z "$REPLAY_NEIGHBOUR_PROFILE" ] || {
    warmup_end+=(-warmup-from-file "/work/steps/$name/$NEIGHBOUR_FROM_FILE") full_minute_s=$FULL_MINUTE_SECONDS
    neighbour=(replay_neighbour_start "$name" "$warmup" "$duration")
  }
  [ -z "$REPLAY_WINDOW_END_FILE" ] || window_end=(-window-end-file "$REPLAY_WINDOW_END_FILE")
  [ -z "$probe" ] || probe_args=(-probe "$probe")
  if [ -n "$fake_latency" ]; then
    probe_args+=(-github-fake "http://${P}github-fake.$NS.svc:9022")
    step_parts+=,pr_subscribers
  fi
  [ -z "${OPT[rollout-at]:-}" ] || step_parts+=,rollout
  [ -z "${OPT[background-multiple]:-}" ] || step_parts+=,phase
  [ -z "${OPT[webhook-rates]:-}" ] || step_parts+=,webhooks
  if [ "$copy_source" = seed ]; then
    step_parts+=,attribution
    attribution_issue_check "replay-mix $name"
    probe_args+=(-attribution-stage "$ATTRIBUTION_STAGE_ROWS" -attribution-repos "$(IFS=,; echo "${MERGE_WINDOW_REPOS_PRODUCTION[*]}")")
    note "replay-mix $name: the run stages $ATTRIBUTION_STAGE_ROWS stored pull requests for delivery reconcile's next attribution pass as its window opens (loadgen run -attribution-stage)"
  fi
  local change
  for change in ${MIX_CHANGES[@]+"${MIX_CHANGES[@]}"}; do probe_args+=(-mix-change "$change"); done
  [ -z "${OPT[share]:-}" ] || probe_args+=(-share "${OPT[share]}")
  [ -z "${OPT[mix-top-up]:-}" ] || probe_args+=(-mix-top-up "/work/steps/$name/mix-top-up-${OPT[mix-top-up]##*/}")
  [ -z "${OPT[mix-items]:-}" ] || probe_args+=(-mix-items "/work/steps/$name/mix-items-${OPT[mix-items]##*/}")
  [ -z "${OPT[agent-sessions]:-}" ] || probe_args+=(-agent-sessions "/work/steps/$name/agent-sessions-of-the-hour.json")
  [ -z "${OPT[search-profile]:-}" ] || probe_args+=(-search-profile "/work/steps/$name/search-profile-${OPT[search-profile]##*/}")
  [ -z "${OPT[search-profile]:-}" ] || probe_args+=(-search-pools /work/search-pools.json)
  [ -z "${OPT[search-replace-missing]+set}" ] || probe_args+=(-search-replace-missing)
  [ -z "${OPT[create-project]:-}" ] || probe_args+=(-mix-create-project "${OPT[create-project]}")
  [ -z "${OPT[search-header]:-}" ] || probe_args+=(-search-header "${OPT[search-header]}")
  [ -z "${OPT[goroutine-interval]:-}" ] || probe_args+=(-goroutine-interval "${OPT[goroutine-interval]}")
  [ -z "$REPLAY_MEAN_RATE" ] || probe_args+=(-mean-rate)
  [ -z "$schedule_path" ] || probe_args+=(-schedule "$schedule_path" -schedule-start-minute "${OPT[schedule-start-minute]-0}")
  [ -z "$plan_path" ] || probe_args+=(-plan "$plan_path")
  if [ -n "${OPT[merges-per-day]:-}" ]; then
    probe_args+=(-merges-per-day "${OPT[merges-per-day]}" -merge-heads "$COPY_DIR/seeded-heads.json" -merge-settings "$COPY_DIR/delivery-settings.json")
    [ -z "${OPT[merge-views]:-}" ] || probe_args+=(-merge-views "${OPT[merge-views]}")
  fi
  [ -z "$FAILOVER_INSTANCE" ] || failover_loadgen "$name"
  run_seconds=$((warmup + full_minute_s + $(duration_seconds "$duration") + 20 + RUNNER_RUN_SLACK_SECONDS + REPLAY_EXTRA_SECONDS))
  replay_pods_listing "$name" "$dir" start
  : >"$dir/pods-watch.events"
  replay_deleted_watch_start "$name" "$dir"
  replay_pod_clocks_start "$name" "$dir"
  session_list_registry_live "$name"
  stand_in_served "$name" before
  stand_in_flag "$name"
  local pg_log_since
  pg_log_since=$(utc_now)
  pg_log_start "$dir/postgres.log"
  [ "$layout" != split ] || probe_args+=(-dispatch-pods "http://${P}dispatch-pods.$NS.svc:$REPLAY_METRICS_PORT")
  note "replay-mix $name: starting the replay (loadgen run -source mix)"
  REPLAY_STARTED_AT=$(utc_ms) REPLAY_RUNS=1
  replay_window_plan "$(now)" "$warmup" "$(duration_seconds "$duration")"
  runner_start "$REPLAY_LOGIN" "$JOB_SECRETS" "replay-mix-$name" \
    "${REPLAY_LOADGEN[@]}" -source mix -allow-foreign -name "$name" -out "/work/steps/$name" -events 0 -requests 0 -live-resume \
    -mix "/work/steps/$name/$base" -copy /work/copy/copy.json -mix-hour "$hour" \
    "${REPLAY_CREDENTIAL_FLAGS[@]}" \
    ${REPLAY_SESSION_FLAGS[@]+"${REPLAY_SESSION_FLAGS[@]}"} \
    -rate-multiple "$rate" -session-multiple "$sess" ${OPT[registered-session-multiple]:+-registered-session-multiple "${OPT[registered-session-multiple]}"} -duration "$duration" ${window_end[@]+"${window_end[@]}"} -warmup "${warmup}s" ${warmup_end[@]+"${warmup_end[@]}"} -grace 20s \
    -rng-seed 1 -build-commit "$(state .dispatch_commit)" -step-parts "$step_parts" \
    -harness-image-ref "${LOADTEST_IMAGE_REF:-}" -harness-commit "${LOADTEST_CLUSTER_COMMIT:-}" \
    ${probe_args[@]+"${probe_args[@]}"} ${STAND_IN_FLAG[@]+"${STAND_IN_FLAG[@]}"} "${ENDPOINTS[@]}"
  # loadgen webhooks' peak is the busiest hour of the deliveries, not the hour of a load by agents.
  local webhook_hour=${OPT[webhook-hour]:-}
  [ -n "$webhook_hour" ] || webhook_hour=$(mix_hour "$mix") || webhook_hour=$hour
  [ -z "${OPT[webhook-rates]:-}" ] ||
    replay_webhooks_start "$name" "webhooks-$name" "/work/steps/$name/$WEBHOOKS_FILE" "/work/steps/$name/$base" "$webhook_hour" "$((REPLAY_LISTS_SECONDS + run_seconds))s" \
      -rate-multiple "${OPT[webhook-rate-multiple]:-$rate}" \
      -nats "nats://${P}nats.$NS.svc:4222" ${OPT[share]:+-share "${OPT[share]}"}

  if replay_lists_wait "$name" "$dir" "$name" "replay-mix-$name" ${neighbour[@]+"${neighbour[@]}"}; then
    replay_window_plan "$REPLAY_LOAD_S" "$warmup" "$(duration_seconds "$duration")"
    replay_mix_arms_fire "$name"
  elif [ "$name" = "$SWAP_STEP" ]; then
    swap_end replay_end "the replay ended before its load began"
  fi
  [ -z "$FAILOVER_INSTANCE" ] || failover_answer "$name" "$run_seconds"

  local rc
  rc=$(runner_wait "replay-mix-$name" "$run_seconds" "$dir")
  REPLAY_RUNS=""
  [ "$rc" = 0 ] || note "replay-mix $name: loadgen run ended with exit $rc (see $RUN_DIR/logs/replay-mix-$name.log)"
  [ -z "${OPT[webhook-rates]:-}" ] || replay_webhooks_stop "$name" "$dir"
  stand_in_served "$name" end

  note "replay-mix $name: stopping loadgen pg-statements at the window's end, before the drain"
  runner_stop "pg-$name" TERM || note "replay-mix $name: stopping pg-statements returned non-zero; it keeps whatever it wrote"
  [ -z "$REPLAY_WARMUP_FROM" ] || replay_neighbour_stop "$name" "$dir"
  replay_background "$name" end
  [ "$copy_source" != seed ] || attribution_passes_read "$name"

  local drain=$((REPLAY_DRAIN_SECONDS + 2 * REPLAY_SCRAPE_INTERVAL))
  [ "$name" != "$CONNECTION_MEMORY_STEP" ] || connection_memory_count "$name" "$dir"
  note "replay-mix $name: draining for $drain s (60 s and two scrape intervals) with every Dispatch process up"
  sleep "$drain"
  replay_pod_clocks_stop "$name" "$dir"
  db_readings_wait "$name" "$dir"
  [ -n "$REPLAY_NO_WORKER" ] || outbox_watch_stop "$name" "$dir"

  replay_pods_json "$name" "$dir"
  runner_put "$dir/pods.json" "/work/steps/$name/pods.json"
  replay_pods_listing "$name" "$dir" end
  replay_deleted_watch_stop "$name" "$dir"
  replay_disturbed_pods "$name" "$dir"
  note "replay-mix $name: stopping the per-process sampler"
  runner_stop "scrape-$name" TERM || note "replay-mix $name: stopping the sampler returned non-zero"

  replay_images_json "$name"

  [ "$name" != "$CONNECTION_MEMORY_SPLIT_STEP" ] || connection_memory_split "$name" "$dir" step_end shared_ended
  replay_logs_follow "$name" "$dir"
  note "replay-mix $name: stopping each Dispatch process, so its log holds its whole life"
  local stopd
  REPLAY_STOPPING_AT=$(utc_ms)
  for stopd in "${REPLAY_DISPATCH_DEPLOYMENTS[@]}"; do
    if [ -n "${OPT[fleet]:-}" ]; then
      scale_to "$stopd" 0 "" "$BUILD_LABEL=$stopd"
    else
      scale_to "$stopd" 0
    fi
  done
  REPLAY_STOPPED_AT=$(utc_ms)
  replay_logs_stop "$name"
  embed_job=$(state '.stub_embed_job // empty') || embed_job=""
  stub_embed_stop "replay-mix $name"
  runner_exec cp "/work/logs/$embed_job.log" "/work/steps/$name/stub-embed.log" ||
    note "replay-mix $name: copying the stub embedder's log into the step directory failed; judge-input reads no stub-embed.log"
  runner_stop "stub-legion-$name" TERM || note "replay-mix $name: stopping the Legion daemons' stand-in returned non-zero"
  if [ -n "$fake_latency" ]; then
    runner_stop "pr-subscribers-$name" TERM || note "replay-mix $name: stopping loadgen pr-subscribers returned non-zero"
    rc=$(runner_wait "pr-subscribers-$name" 60 "$dir")
    [ "$rc" = 0 ] || note "replay-mix $name: loadgen pr-subscribers ended with $rc; its record says what it held (see $dir/pr-subscribers-$name.log)"
  fi
  [ "$name" != "$CONNECTION_MEMORY_SPLIT_STEP" ] || connection_memory_split "$name" "$dir" stopped

  replay_pg_log "$name" "$dir" "$pg_log_since"
  replay_collect "$name" "$dir" "$pg_log_since"
  replay_db_cpu "$name" "$dir"
  [ "$name" != "$CONNECTION_MEMORY_STEP" ] || connection_memory_record "$name" "$dir"
  copy_vectors_after "$name"
  [ "$name" = "$CONNECTION_MEMORY_SPLIT_STEP" ] || replay_judge "$name" "/work/steps/$name/$base"
  [ "$name" != "$CONNECTION_MEMORY_STEP" ] && [ "$name" != "$CONNECTION_MEMORY_SPLIT_STEP" ] || connection_memory_ship "$name"
  runner_stop stub-broker TERM || die "stopping the replay broker before credential removal failed"
  rc=$(runner_wait stub-broker 60)
  [[ $rc =~ ^[0-9]+$ ]] || die "waiting for the replay broker to stop failed"
  copy_is_ours "the replay credentials" || die "the lock no longer owns the replay credentials"
  runner_exec rm -rf -- "$REPLAY_CREDENTIAL_DIR" || die "removing the replay credentials failed"
  stub_broker_start
  [ "$name" != "$AFTER_HOUR_STEP" ] || kept_periods_measured "$name" "$dir"

  [ -z "${OPT[rollback-after-ddl]:-}" ] || replay_rollback_after_ddl "$name"
  note "replay-mix $name done: steps/$name (loadgen judge, in the issue pod, reads the Job's log for the verdict)"
}

replay_rollback_after_ddl() {
  local name=$1 commit=${OPT[rollback-after-ddl]} image ready=/healthz pod body="" log said
  image=$(image_for_commit "$commit")
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  if "$MIGRATE_CARRIES"; then
    ready=/readyz
    if [ "$(state '.migrate_job != false')" = true ]; then
      migrate_job_run "${P}dispatch" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on "${PROBE_VALUES[@]}" ||
        die "replay-mix $name: --rollback-after-ddl stopped the run, since no server of $commit may start: $MIGRATE_ERROR"
    else
      migrate_job_skipped dispatch "the servers of $commit" "$commit" ||
        die "replay-mix $name: --rollback-after-ddl stopped the run, since no server of $commit may start: $MIGRATE_ERROR"
    fi
  fi
  copy_is_ours "deployment ${P}dispatch" ||
    die "refusing to render deployment ${P}dispatch in $NS with $image: the lock does not give this run that deployment (above), and rendering it would replace another run's copy under it"
  # shellcheck disable=SC2016 # $c, $i, $s and $t are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i | .migrate_step = $s | .settings_table = $t' \
    --arg c "$commit" --arg i "$image" --argjson s "$MIGRATE_CARRIES" --argjson t "$PROBE_SETTINGS"
  note "replay-mix $name: --rollback-after-ddl: starting the server of $commit ($image) on the head-migrated copy"
  isolated dispatch_listener_roll
  ((ISOLATED_RC == 0)) || note "replay-mix $name: --rollback-after-ddl: dispatch-listener of $commit was not ready (above), so the server of $commit is read with no listener to call"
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
    log=$RUN_DIR/logs/rollback-$commit.log
    (umask 077 && kube exec "deployment/${P}dispatch" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" -tail=20 >"$log" 2>/dev/null) || true
    said=$(server_log_typed <"$log" | sed '/^$/d' | tr '\n' ' ')
    note "replay-mix $name: --rollback-after-ddl: the server of $commit does NOT serve the head-migrated copy (it was not ready on $ready, exit $ISOLATED_RC); the last lines it logged are in $log, and they give: ${said:-none}"
  fi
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
  parse "namespace run manifest from-dir migrate-deadline" "" "$@"
  positional 0 "no positional arguments"
  local manifest=${OPT[manifest]:-} from_dir=${OPT[from-dir]:-} why servers
  if [ -z "$manifest" ]; then
    use_run
    manifest=$RUN_DIR/tmp/replay-default.json
    replay_default_manifest "$LOADGEN" "$manifest"
  fi
  replay_manifest_valid "$manifest"
  why=$(replay_seed_refusal "$manifest")
  [ -z "$why" ] || die "replay-prepare: $why; refusing before it touches the copy"
  [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "replay-prepare: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none); refusing before it touches the copy"
  [ -z "$from_dir" ] || [ -d "$from_dir" ] || die "replay-prepare: --from-dir $from_dir is not a directory"
  [ -z "${OPT[manifest]:-}" ] || use_run
  [ "$(state '.layout // "all"')" = all ] ||
    die "replay-prepare: run $RUN has layout $(state .layout); replay-prepare starts the one Deployment of every role and waits on its background fills, so it runs on a copy brought up with --layout all"
  several_servers_refuse replay-prepare "replay-prepare starts one and waits for it to idle, so the replays after it would measure one"
  replay_prepare_run "$manifest" "$from_dir"
}

cmd_replay() {
  parse "namespace run from to typing-peers typing-rate typing-docs open-docs migrate-deadline" "typing" "$@"
  positional 1 "NAME"
  use_run
  several_servers_refuse replay "replay reads Dispatch's profiles and /metrics through a Service, which picks a pod for each connection"
  typing_parse
  open_docs_parse || return 1
  run_replay "${POS[0]}" "${OPT[from]:-0}" "${OPT[to]:-39m}" replay
}

cmd_open_docs() {
  parse "namespace run multiple warmup duration updates-per-minute nats-down migrate-deadline" "count-notifications markers qualify-handover" "$@"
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
    # shellcheck disable=SC2016 # $sizes is jq's variable
    jq -r --argjson sizes "$LISTENER_SIZES_DEFAULT" '"run \(.run): commit \(.dispatch_commit), Postgres \(.postgres.tier), created \(.created)",
      ($sizes + . | "listener: cpu \(.listener_cpu), memory \(.listener_memory), ComputeClass \(.listener_compute_class // "none")")' "$STATE"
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
  parse "namespace run" "discard-copy" "$@"
  positional 0 "no positional arguments"
  local lock lock_run="" run=${OPT[run]:-} holder why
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
  [ "$lock_run" = "$run" ] || run_prefix_find "$run"
  why=$(held_copy_stays "${OPT[discard-copy]:-}") || exit 1
  [ -z "$why" ] || die "down: nothing was removed: $why"
  down_run
}

run_prefix_find() {
  local got name
  got=$(kube get configmaps,secrets -l "$RUN_LABEL=$1" -o name) || die "$CMD: kubectl could not read which name the parts of run $1 carry; nothing was removed"
  P=""
  while IFS= read -r name; do
    name=${name#*/}
    case $name in
      *-dispatch-loadtest-lock) P=${name%dispatch-loadtest-lock} ;;
      *-loadtest-run-state) P=${name%loadtest-run-state} ;;
    esac
  done <<<"$got"
  LOCK=${P}dispatch-loadtest-lock RUN_STATE_SECRET=${P}loadtest-run-state
}

end_run_ids() {
  local got name names=()
  if [ -n "${2:-}" ]; then
    got=$(kube get "$COPY_KINDS" -l "$RUN_LABEL=$2,dispatch-loadtest/role!=recall-evidence" -o name) || return 1
    [ -z "$got" ] || printf '%s\n' "$2"
    return 0
  fi
  for name in dispatch-loadtest-lock nats-config oidc-issuer stub-chat-cert stub-file-store-cert stub-identity-cert stub-embed-cert stub-merge-window-sample github-fake-graphql-costs; do
    names+=("configmap/$1-$name")
  done
  for name in dispatch-credentials listener-credentials postgres-credentials loadtest-run-state stub-file-store-account stub-legion-tokens nats-box-contexts; do
    names+=("secret/$1-$name")
  done
  for name in dispatch dispatch-listener listener nats-box oidc-issuer dispatch-fill dispatch-m1 dispatch-rank github-fake stub-merge-window; do
    names+=("deployment/$1-$name")
  done
  for name in dispatch dispatch-listener listener postgres nats nats-headless oidc-issuer storage stub-chat stub-broker stub-identity stub-legion stub-embed stub-merge-window github-fake dispatch-fill dispatch-m1 dispatch-rank dispatch-pods; do
    names+=("service/$1-$name")
  done
  for name in runner restore migrate-probe; do names+=("job/$1-$name"); done
  for name in dispatch dispatch-rank; do names+=("job/migrate-$1-$name"); done
  names+=("statefulset/$1-postgres" "persistentvolumeclaim/$1-data-$1-postgres-0" "persistentvolumeclaim/$1-postgres-0-private-log" "statefulset/$1-nats" "persistentvolumeclaim/$1-nats-js-$1-nats-0"
    "persistentvolumeclaim/$1-nats-js-$1-nats-1" "persistentvolumeclaim/$1-nats-js-$1-nats-2")
  got=$(kube get "${names[@]}" --ignore-not-found -o json) || return 1
  jq -rs --arg l "$RUN_LABEL" '[.[] | if .kind == "List" then .items[] else . end | .metadata.labels[$l] // empty] | unique | .[]' <<<"$got"
}

end_run_allowed() {
  local job=$1 run=$2 pod=$1- lock holder why
  lock=$(kube_lock_get) || exit 1
  if [ "$(jq -r '.data.run // ""' <<<"${lock:-null}")" != "$run" ]; then
    run_prefix_find "$run"
    lock=$(kube_lock_get) || exit 1
  fi
  # shellcheck disable=SC2016 # $r is jq's variable
  holder=$(jq -r --arg r "$run" 'select(.data.run == $r) | .data."holder-pod" // ""' <<<"${lock:-null}") || die "end-run: reading the lock's holder failed; nothing was deleted"
  [ -z "$holder" ] || [[ $holder =~ ^"${pod:0:58}"[a-z0-9]{5}$ ]] ||
    die "end-run: the lock names $holder as the holder of run $run, and that is no pod of the Job $job; nothing was deleted. Give the Job that holds the run an end-run of its own"
  set_run "$run"
  why=$(held_copy_stays "${OPT[discard-copy]:-}") || die "end-run: whether run $run holds a finished copy is not known; nothing was deleted"
  [ -z "$why" ] || die "end-run: nothing was deleted: $why"
}

end_run_leader() {
  local got
  got=$(kube get "job/$1" --ignore-not-found -o json) || return 1
  [ -n "$got" ] || { printf 'gone\n'; return 0; }
  jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // "running"' <<<"$got"
}

# end_run_unnamed JOB: what stands of JOB's run beside its copy: the scratch tool's Jobs from before
# the copy had a run id, which carry JOB's own name as their run label, and parts named as JOB's
# with no run label at all, which no delete by label finds.
end_run_unnamed() {
  local tools bare
  tools=$(kube get jobs -l "$RUN_LABEL=$1,dispatch-loadtest/role=scratch-sql" -o name) && bare=$(kube get "$COPY_KINDS" -l "!$RUN_LABEL" -o name) || return 1
  printf '%s\n' "$tools" "$bare" | grep -F "/$1-" || true
}

# end_run_nap SECONDS: a sleep that a stop of the pod ends at once.
end_run_nap() {
  sleep "$1" &
  wait "$!"
}

cmd_end_run() {
  parse "namespace job at run" "discard-copy" "$@"
  positional 0 "no positional arguments"
  local job=${OPT[job]:-} at=${OPT[at]:-} run=${OPT[run]:-} end left ids leader id seen="" unnamed
  exit_on_signal
  [[ $job =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] && ((${#job} <= (${#run} > 0 ? 63 : RUN_NAME_MAX))) ||
    die "end-run: --job <job> is required: the run-job Job, made with --own-names or holding the run of --run, whose copy is deleted at --at; '$job' is no such name"
  [ -z "$run" ] || valid run "$run" || die "end-run: --run '$run' is not a run id cluster.sh makes"
  valid rfc3339 "$at" && end=$(date -u -d "$at" +%s) ||
    die "end-run: --at <time> is required, as RFC 3339: the fixed time at which the run is deleted; '$at' is no such time"
  note "end-run: deletes what is left of $job's run at $at; ends sooner once the Job has ended and nothing of its run is left"
  while ((left = end - $(now), left > 0)); do
    leader=$(end_run_leader "$job") || leader=unread
    [ "$leader" = gone ] || [ "$leader" = unread ] || seen=1
    if [ -n "$seen" ] && [ "$leader" != running ] && [ "$leader" != unread ] && ids=$(end_run_ids "$job" "$run") && unnamed=$(end_run_unnamed "$job") && [ -z "$ids$unnamed" ]; then
      note "end-run: $job has ended ($leader) and nothing of its run is left"
      return 0
    fi
    end_run_nap "$((left < END_RUN_POLL_SECONDS ? left : END_RUN_POLL_SECONDS))"
  done
  ids=$run
  [ -n "$run" ] || ids=$(end_run_ids "$job" "") || die "end-run: reading what is left of $job's run failed"
  for id in $ids; do
    valid run "$id" || die "end-run: $job's copy carries the run id '$id', which is not one cluster.sh makes; nothing of it was deleted"
    end_run_allowed "$job" "$id"
  done
  leader=$(end_run_leader "$job") || die "end-run: reading the Job $job failed"
  if [ "$leader" = running ]; then
    note "end-run: $job still runs at $at; deleting it first, since it would make its parts again"
    kube delete "job/$job" --ignore-not-found --cascade=foreground --wait=false >/dev/null || die "end-run: deleting the Job $job failed"
    end=$(($(now) + END_RUN_LEADER_SECONDS))
    while leader=$(end_run_leader "$job") || leader=unread; [ "$leader" = running ] || [ "$leader" = unread ]; do
      (($(now) < end)) || die "end-run: the Job $job is still there $END_RUN_LEADER_SECONDS s after its delete"
      end_run_nap 10
    done
  fi
  ids=$(end_run_ids "$job" "$run") || die "end-run: reading what is left of $job's run failed"
  for id in $ids; do
    valid run "$id" || die "end-run: $job's copy carries the run id '$id', which is not one cluster.sh makes; nothing of it was deleted"
    note "end-run: $job's run $id is still up at $at, its Job $leader; deleting it"
    set_run "$id"
    down_run
  done
  kube delete jobs -l "$RUN_LABEL=$job,dispatch-loadtest/role=scratch-sql" --ignore-not-found --cascade=foreground >/dev/null || die "end-run: deleting $job's scratch tool Jobs failed"
  unnamed=$(end_run_unnamed "$job") || die "end-run: reading the parts named as $job's failed"
  [ -z "$unnamed" ] || die "end-run: these parts are named as $job's and carry no run label, so nothing deleted them: $(tr '\n' ' ' <<<"$unnamed")"
  note "end-run: nothing of $job's run is left"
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
  parse "namespace storage-class dispatch-commit pg-major production-repo pg-volume pg-log-volume source-size-gib claim-multiple pg-cpu pg-memory pg-compute-class dispatch-cpu dispatch-memory runner-cpu runner-memory runner-compute-class ${LISTENER_SIZE_FLAGS[*]} listener-image nats-image nats-volume stored-order-source stored-order-checker-commit browsertype-commit database db-host db-port db-instance db-login-secret prod-address instance-prefix grace-seconds prestop-seconds migrate-deadline chat-sample chat-no-record gateway-sample gateway-no-record broker-sample broker-no-record identity-sample identity-no-record legion-sample file-store-sample file-store-no-record file-store-latency profile manifest upload-issue keep-for" "keep no-migrate-job attribute-spend" "$@"
  positional 0 "no positional arguments"
  local step_d hour_d replay_to refine collect_rc issue=${OPT[upload-issue]:-} manifest=${OPT[manifest]:-} why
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
  if [ -n "$manifest" ]; then
    replay_manifest_valid "$manifest"
    [ "$(jq '.seed == null' "$manifest")" = true ] || [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
      die "all: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none)"
  fi
  RUN_TAKEN=""
  trap all_exit EXIT
  exit_on_signal
  up_run
  manifest=${manifest:-$REPLAY_MANIFEST}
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

runjob_listeners_check() {
  local -a args=("$@")
  local sessions=${OPT[production-listener-namespace]:-} dispatch=${OPT[production-dispatch-namespace]:-}
  local context=${OPT[production-context]:-} unread=${OPT[production-unread]:-} i flag sizes problems more
  case $1 in
    up | tenfold | all) ;;
    *) return 0 ;;
  esac
  for ((i = 0; i < ${#args[@]}; i++)); do
    flag=${args[i]#--}
    [[ ${args[i]} == --* && " ${LISTENER_SIZE_FLAGS[*]} " == *" $flag "* ]] || continue
    [ -z "${OPT[$flag]+set}" ] ||
      die "run-job: --$flag appears twice in the cluster.sh args, so run-job cannot tell which to check; give it once; no manifest was printed"
    ((i + 1 < ${#args[@]})) || die "run-job: --$flag at the end of the cluster.sh args names no value"
    OPT[$flag]=${args[i + 1]}
  done
  sizes=$(listener_sizes run-job) || exit 1
  if [ -n "$unread" ]; then
    [ -z "$sessions$dispatch$context" ] ||
      die "run-job: --production-unread was given with --production-listener-namespace, --production-dispatch-namespace or --production-context: it states why production's listeners are not read, and they name where to read them"
    valid words "$unread" ||
      die "run-job: --production-unread '$unread' holds a quote, a backslash, |, & or a control character, or is over 200 characters: the Job's annotation carries these words"
    note "run-job: production's listeners were not read, so their sizes are unchecked: $unread"
    return 0
  fi
  [ -n "$sessions" ] && [ -n "$dispatch" ] ||
    die "run-job: --production-listener-namespace <ns> and --production-dispatch-namespace <ns> are required, the namespaces of production's deployments envoy-listener and dispatch-listener, whose sizes the copy's listeners are held to; where they cannot be read, --production-unread <why> states why; no manifest was printed"
  valid namespace "$sessions" || die "run-job: --production-listener-namespace '$sessions' is not a namespace name"
  valid namespace "$dispatch" || die "run-job: --production-dispatch-namespace '$dispatch' is not a namespace name"
  problems=$(runjob_listener_differs "$sessions" envoy-listener listener "$sizes" "$context") || exit 1
  more=$(runjob_listener_differs "$dispatch" dispatch-listener dispatch-listener "$sizes" "$context") || exit 1
  problems+=${problems:+${more:+; }}$more
  [ -z "$problems" ] || die "run-job: $problems; no manifest was printed"
}

runjob_listener_differs() {
  local NS=$1 deployment=$2 copy=$3 sizes=$4 context=() live
  [ -z "$5" ] || context=(--context "$5")
  live=$(kube_read get deployment "$deployment" -o json ${context[@]+"${context[@]}"}) ||
    die "run-job: could not read production's deployment $deployment in $NS (above), so the copy's sizes are unchecked: give a --production-context that may read it, or --production-unread <why> in place of the namespaces; no manifest was printed"
  # shellcheck disable=SC2016 # $d, $c, $s, $r, $given and $key are jq's variables
  jq -r --arg d "$deployment" --arg c "$copy" --argjson s "$sizes" '
    def cpu: (if endswith("m") then .[:-1] | tonumber else tonumber * 1000 end) | round
      | if . % 1000 == 0 then "\(. / 1000)" else "\(.)m" end;
    def memory: . as $given | ((capture("^(?<n>[0-9]+)(?<u>[KMGT]i)$") // error("\($given) is no size in Ki, Mi, Gi or Ti"))
        | (.n | tonumber) * {Ki: 1, Mi: 1024, Gi: 1048576, Ti: 1073741824}[.u])
      | if . % 1048576 == 0 then "\(. / 1048576)Gi" else $given end;
    ($c | gsub("-"; "_")) as $key
    | (first(.spec.template.spec.containers[] | select(.name == "envoy-listener")) // error("it has no container envoy-listener")).resources as $r
    | [["cpu", ($r.requests.cpu | cpu), ($r.limits.cpu | cpu), ($s[$key + "_cpu"] | cpu)],
       ["memory", ($r.requests.memory | memory), ($r.limits.memory | memory), ($s[$key + "_memory"] | memory)]]
    | map(select(.[1] != .[3] or .[2] != .[3])
        | "production'"'"'s deployment \($d) has \(.[0]) \(.[1]) in requests and \(.[2]) in limits, and the copy'"'"'s \($c) would have \(.[3]): give --\($c)-\(.[0]) \(.[2]) after --")
    | join("; ")' <<<"$live" ||
    die "run-job: production's deployment $deployment in $NS gives no CPU and memory of its listener that can be compared (above), so the copy's sizes are unchecked; --production-unread <why> in place of the namespaces states why; no manifest was printed"
}

runjob_staging() {
  [ -z "$RUNJOB_SAMPLE_SCRATCH" ] || return 0
  caller_exit_trap=$(trap -p EXIT)
  RUNJOB_SAMPLE_SCRATCH=$(umask 077 && mktemp -d) || die "run-job: making the staging directory failed"
  trap 'rm -rf -- "$RUNJOB_SAMPLE_SCRATCH"' EXIT
}

run_job_private_check() {
  local i word
  local words="run-job: a manifest takes --private-projects none alone, and none was printed. The copy finds by itself the projects that were private at the recovery point; for one switched to private since, restore from a newer recovery point"
  for ((i = 1; i <= $#; i++)); do
    word=${!i}
    if [ "$word" = --private-projects ]; then
      { [ "${*:i + 1:1}" = none ] && [[ ${*:i + 2:1} == '' || ${*:i + 2:1} == --* ]]; } || die "$words"
    elif [ "$word" = --accept-private-projects ] || [ "$word" = --accept-private-reason ]; then
      OPT[${word#--}]=${*:i + 1:1}
    elif [[ $word =~ (^|[[:space:]])--?(accept-)?private-projects([=[:space:]]|$) ]]; then
      die "$words"
    fi
  done
  accept_private_check
  [ -z "${OPT[accept-private-projects]:-}" ] || [ -n "${OPT[create]:-}" ] ||
    die "run-job: --accept-private-projects needs --create: without it run-job prints the manifest, whose Secret holds the file"
}

run_job_public_check() {
  local i word cmd=$1 file="" copy="" instance="" needs=""
  case $cmd in start | tenfold | prepare | shape | failover | derive) needs=1 ;; esac
  for ((i = 2; i < $#; i++)); do
    word=${*:i + 1:1}
    case ${!i} in
      --seed-manifest) needs="" ;;
      --prepare-record) ! jq -e '.seed != null' "$word" >/dev/null 2>&1 || needs="" ;;
      --public-projects) file=$word ;;
      --reuse-copy | --copy-record) copy=$word ;;
      --prepared | --instance | --db-instance) instance=$word ;;
    esac
  done
  [[ " $* " != *" --seed "* ]] || needs=""
  [ -z "$needs$file" ] || public_projects_check "run-job: $cmd" "$file" "$copy" "$instance"
}

run_job_log_run_check() {
  local needs=""
  case $1 in up | all | tenfold | prepare | derive | calibrate | shape | failover) needs=1 ;; esac
  [[ " $* " != *" --take-over "* && " $* " != *" --print-requests "* ]] || needs=""
  [ -z "$needs${LOADTEST_LOG_RUN:-}" ] || valid log_run "${LOADTEST_LOG_RUN:-}" ||
    die "run-job: LOADTEST_LOG_RUN '${LOADTEST_LOG_RUN:-}' is not i<4 digits>-<number>: the run that the servers' lines name"
}

run_job_file_search_check() {
  local i record="" ready="" waits="" base=""
  case $1 in tenfold | shape | failover | prepare) ;; *) return 0 ;; esac
  for ((i = 2; i < $#; i++)); do
    case ${!i} in
      --reuse-copy) record=${*:i + 1:1} ready=$record ;;
      --copy-record) ready=${*:i + 1:1} ;;
      --tree-fill-wait) waits=1 ;;
    esac
  done
  dispatch_env_split "$@"
  file_search_fits "run-job: $1" "$(given_settings)" "$record"
  [[ $1 != shape || " $* " != *" --base-build "* ]] || base=1
  [ -z "$ready" ] || [ -n "$waits" ] || copy_ready_named "run-job: $1" "$ready" "$base"
}

cmd_run_job() {
  local -a outer=() inner=()
  local a seen=0
  for a in "$@"; do
    if [ "$seen" = 0 ] && [ "$a" = -- ]; then seen=1; continue; fi
    if [ "$seen" = 0 ]; then outer+=("$a"); else inner+=("$a"); fi
  done
  [ "$seen" = 1 ] ||
    die "run-job: the cluster.sh args come after -- (run-job --name <job> --namespace <ns> --image <ref@sha256> --active-deadline-seconds <n> --production-listener-namespace <ns> --production-dispatch-namespace <ns> -- <cluster.sh args...>)"
  parse "namespace name image active-deadline-seconds production-listener-namespace production-dispatch-namespace production-context production-unread retries" "create own-names" "${outer[@]}"
  positional 0 "no positional arguments before --"
  local name=${OPT[name]:-} image=${OPT[image]:-} deadline=${OPT[active-deadline-seconds]:-} own=${OPT[own-names]:-}
  ((${#inner[@]} > 0)) || die "run-job: no cluster.sh args after --; the Job runs cluster.sh <args...>"
  run_job_private_check "${inner[@]}"
  [ -n "$name" ] || die "run-job: --name <job> is required: the Job's name (up makes the run id)"
  [[ $name =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] ||
    die "run-job: --name '$name' is not a Kubernetes object name (a DNS label: at most 63 characters, lowercase letters, digits and '-', beginning and ending with a letter or digit)"
  [ -z "$own" ] || ((${#name} <= RUN_NAME_MAX)) ||
    die "run-job: --own-names takes a --name of at most $RUN_NAME_MAX characters, which each object of the run's copy takes ahead of its own name, so the longest stays a DNS label: '$name' is ${#name}"
  [ -n "$image" ] || die "run-job: --image <ref@sha256> is required: a digest of packages/envoy/docker/loadtest.Dockerfile carrying cluster.sh, kubectl, jq, loadgen and fixturebuckets"
  valid image "$image" || die "run-job: --image '$image' is not registry/repository@sha256:<digest>"
  [ -n "$deadline" ] || die "run-job: --active-deadline-seconds <n> is required: the Job's activeDeadlineSeconds, the operator's bound on the run"
  [[ $deadline =~ ^[1-9][0-9]*$ ]] || die "run-job: --active-deadline-seconds '$deadline' is not a whole number of seconds"
  local retries=${OPT[retries]:-0}
  [[ $retries =~ ^[0-9]$ ]] || die "run-job: --retries '$retries' is not a whole number from 0 to 9: how many further pods the Job may start"
  [ "$retries" = 0 ] || [ "${inner[0]}" = end-run ] ||
    die "run-job: --retries is for end-run alone: a second pod of any other command would start its run again"
  if [ "${inner[0]}" = end-run ]; then
    local a at_s=""
    for ((a = 1; a + 1 < ${#inner[@]}; a++)); do [ "${inner[a]}" != --at ] || ! valid rfc3339 "${inner[a + 1]}" || at_s=$(date -u -d "${inner[a + 1]}" +%s); done
    [ -n "$at_s" ] || die "run-job: end-run takes --at <time>, as RFC 3339"
    ((deadline >= at_s - $(now) + END_RUN_SPARE_SECONDS)) ||
      die "run-job: --active-deadline-seconds $deadline ends the end-run Job before its --at and the $END_RUN_SPARE_SECONDS s it needs to delete the run"
  fi
  valid issue "${LEGION_ISSUE:-}" ||
    die "run-job: LEGION_ISSUE ('${LEGION_ISSUE:-}') is not an issue key; the Job carries it so up's lock names it (a Legion pod sets LEGION_ISSUE)"
  run_job_log_run_check "${inner[@]}"
  local mountdir=/etc/loadtest-run-job secretname=$name-files itemsdir=/etc/loadtest-run-job-items itemssecret=$name-items items_file="" items_path=""
  local -a rewritten=("${inner[@]}") found_flags=() found_files=() found_paths=()
  local i flag f size path total=0 sizes="" key n sample_loadgen="" caller_exit_trap="" ci_check factor by_agents="" reading readings_seen=" "
  # Two loads by agents, each with production's keys and callers, are larger than one Secret's 1 MiB.
  for ((i = 0; i + 1 < ${#inner[@]}; i++)); do
    [ "${inner[i]}" != --mix ] || [ "$(mix_schema "${inner[i + 1]}")" != 2 ] || by_agents=1
  done
  ci_check=$(ci_lane_runjob "${inner[@]}") || exit 1
  if [ -n "$ci_check" ]; then
    runjob_staging
    printf '%s\n' "$ci_check" >"$RUNJOB_SAMPLE_SCRATCH/ci-backfill-check.json" ||
      die "run-job: writing the CI backfill's check record failed; no manifest was printed"
    inner+=(--ci-backfill-check "$RUNJOB_SAMPLE_SCRATCH/ci-backfill-check.json")
    rewritten+=(--ci-backfill-check "$RUNJOB_SAMPLE_SCRATCH/ci-backfill-check.json")
  fi
  for ((i = 0; i < ${#inner[@]}; i++)); do
    case ${inner[i]} in
      --check-binary)
        die "run-job: recall's --check-binary is a test binary, over the 1 MiB one Secret holds, so no Job of run-job carries it; run cluster.sh recall --check-binary where the binary is"
        ;;
      --mix | --schedule | --plan | --phase-mix | --headroom-mix | --mix-top-up | --mix-items | --agent-sessions | --search-profile | --reuse-copy | --copy-record | --chat-sample | --gateway-sample | --merge-window-sample | --identity-sample | --broker-sample | --embed-sample | --legion-sample | --file-store-sample | --github-fake-graphql-costs | --webhook-rates | --background-base | --production-peak | \
        --hot-set-relations | --graph-kinds | --embed-query-delays | --production-answers | --production-tables | --before-multiply-sql | --neighbour-profile | --neighbour-schema | --instance-file | --command-file | --check-input | \
        --mark-sql | --guard-sql | --seed-manifest | --prepare-record | --production-flags | --public-projects | --accept-private-projects | --ci-backfill-check)
        flag=${inner[i]#--}
        ((i + 1 < ${#inner[@]})) || die "run-job: ${inner[i]} at the end of the cluster.sh args names no file"
        f=${inner[i + 1]} factor=""
        [ "$flag" != headroom-mix ] || factor=${f%%=*}= f=${f#*=}
        [ -f "$f" ] || die "run-job: ${inner[i]} '$f' is not a file; run-job carries the local file the cluster.sh args name into the Job's Secret"
        path=$flag/${f##*/}
        if [[ -n $by_agents && " mix phase-mix headroom-mix " == *" $flag "* || $flag == mix-items && $f != *.gz ]]; then
          runjob_staging
          gzip -n9c -- "$f" >"$RUNJOB_SAMPLE_SCRATCH/load-$i.gz" || die "run-job: compressing ${inner[i]} '$f' failed; no manifest was printed"
          f=$RUNJOB_SAMPLE_SCRATCH/load-$i.gz path+=.gz
        fi
        size=$(wc -c <"$f") || die "run-job: could not read ${inner[i]} '$f'"
        ((size <= 1048576)) ||
          die "run-job: ${inner[i]} '$f' is $size bytes, over a Secret's 1 MiB (1048576-byte) limit; it cannot be carried in the Job's Secret"
        if [ "$flag" = mix-items ]; then
          items_file=$f items_path=${path##*/}
          rewritten[i + 1]=$itemsdir/$items_path
          ((i++))
          continue
        fi
        if [[ $flag == *-sample ]]; then
          if [ -z "$sample_loadgen" ]; then
            runjob_staging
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
        [ "$key" = "$flag" ] || path=$key/${path#*/}
        found_flags+=("$key")
        found_files+=("$f")
        found_paths+=("$path")
        sizes+="${sizes:+, }${inner[i]} '${inner[i + 1]}' $size bytes"
        total=$((total + size))
        rewritten[i + 1]=$factor$mountdir/$path
        ((i++))
        ;;
      --db-reading)
        ((i + 1 < ${#inner[@]})) || die "run-job: --db-reading at the end of the cluster.sh args names no NAME:EDGES:LIMIT=FILE"
        reading=${inner[i + 1]}
        [[ $reading =~ ^([a-z0-9-]+):[^:=]*:[^:=]*=(.+)$ ]] ||
          die "run-job: --db-reading '$reading' is not NAME:EDGES:LIMIT=FILE, NAME of a-z, 0-9 and '-'"
        flag="db-reading-${BASH_REMATCH[1]}" f=${BASH_REMATCH[2]}
        [[ $readings_seen != *" $flag "* ]] || die "run-job: --db-reading names ${BASH_REMATCH[1]} twice; give each reading a name of its own"
        readings_seen+="$flag "
        [ -f "$f" ] || die "run-job: --db-reading '$reading': '$f' is not a file; run-job carries the local file the cluster.sh args name into the Job's Secret"
        path=$flag/${f##*/}
        size=$(wc -c <"$f") || die "run-job: could not read the file '$f' of --db-reading '$reading'"
        found_flags+=("$flag")
        found_files+=("$f")
        found_paths+=("$path")
        sizes+="${sizes:+, }--db-reading '$reading' $size bytes"
        total=$((total + size))
        rewritten[i + 1]=${reading%%=*}=$mountdir/$path
        ((i++))
        ;;
    esac
  done
  run_job_public_check "${inner[@]}"
  run_job_file_search_check "${inner[@]}"
  [ -z "${LOADTEST_LOG_RUN:-}" ] || rewritten+=(--log-run "$LOADTEST_LOG_RUN")
  ((total <= 1048576)) ||
    die "run-job: the files the cluster.sh args name are $total bytes together ($sizes), over the 1 MiB (1048576 bytes) Kubernetes holds one Secret's data to; they cannot be carried in the Job's Secret"
  runjob_listeners_check "${inner[@]}"
  local args_json file_items
  args_json=$(jq -nc '$ARGS.positional' --args -- "${rewritten[@]}") || die "run-job: could not render the cluster.sh args"
  file_items=$(jq -nc '[$ARGS.positional[] | {key: split("/")[0], path: .}]' --args -- "${found_paths[@]}") ||
    die "run-job: could not render the Secret's file paths"
  local has_files=0
  ((${#found_flags[@]} > 0)) && has_files=1
  session_opts
  local job
  job=$(jq -n --arg billinglabel "$RUN_BILLING_LABEL_KEY" --arg session "$RUN_SESSION" \
    --arg name "$name" --arg ns "$NS" --arg image "$image" --argjson deadline "$deadline" --argjson retries "$retries" \
    --arg issue "$LEGION_ISSUE" --arg clustersh "$RUNJOB_CLUSTER_SH" --arg sa "$RUNJOB_SERVICE_ACCOUNT" \
    --arg cpureq "$RUNJOB_CPU_REQUEST" --arg memreq "$RUNJOB_MEM_REQUEST" \
    --arg cpulim "$RUNJOB_CPU_LIMIT" --arg memlim "$RUNJOB_MEM_LIMIT" --arg ephemeral "$RUNJOB_EPHEMERAL" \
    --arg runlabel "$RUN_LABEL" --arg mountdir "$mountdir" --arg secretname "$secretname" --arg itemsdir "$itemsdir" --arg itemssecret "$itemssecret" --arg itemspath "$items_path" --arg unread "${OPT[production-unread]:-}" \
    --argjson args "$args_json" --argjson hasfiles "$has_files" --argjson fileitems "$file_items" --arg own "$own" '
    {
      apiVersion: "batch/v1", kind: "Job",
      metadata: {name: $name, namespace: $ns, labels: {($runlabel): $name}},
      spec: {
        backoffLimit: $retries, activeDeadlineSeconds: $deadline,
        template: {
          metadata: {labels: ({($runlabel): $name} + (if $billinglabel == "" then {} else {($billinglabel): $session} end)),
            annotations: {"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}},
          spec: {
            serviceAccountName: $sa, automountServiceAccountToken: true, restartPolicy: "Never",
            terminationGracePeriodSeconds: 600,
            containers: [{
              name: "cluster", image: $image, command: [$clustersh], args: $args,
              env: ([
                {name: "LOADTEST_CLUSTER_IN_CLUSTER", value: "1"},
                {name: "LEGION_ISSUE", value: $issue},
                {name: "LOADTEST_IMAGE", value: $image},
                {name: "LOADTEST_IMAGE_REF", value: $image},
                {name: "LOADTEST_JOB_DEADLINE_SECONDS", value: ($deadline | tostring)},
                {name: "POD_UID", valueFrom: {fieldRef: {fieldPath: "metadata.uid"}}}
              ] + (if $own == "" then [] else [{name: "LOADTEST_RUN_NAME", value: $name}] end)
                + (if $session == "" then [] else [{name: "DISPATCH_SESSION_ID", value: $session}] end)
                + (if $billinglabel == "" then [] else [{name: "LOADTEST_BILLING_LABEL_KEY", value: $billinglabel}] end)),
              resources: {requests: {cpu: $cpureq, memory: $memreq, "ephemeral-storage": $ephemeral}, limits: {cpu: $cpulim, memory: $memlim, "ephemeral-storage": $ephemeral}}
            }]
          }
        }
      }
    }
    | if $hasfiles == 1 then
        .spec.template.spec.containers[0].volumeMounts = [{name: "run-job-files", mountPath: $mountdir, readOnly: true}]
        | .spec.template.spec.volumes = [{name: "run-job-files", secret: {secretName: $secretname, items: $fileitems}}]
      else . end
    | if $itemspath == "" then . else
        .spec.template.spec.containers[0].volumeMounts += [{name: "run-job-items", mountPath: $itemsdir, readOnly: true}]
        | .spec.template.spec.volumes += [{name: "run-job-items", secret: {secretName: $itemssecret, items: [{key: "mix-items", path: $itemspath}]}}]
      end
    | if $unread == "" then . else .metadata.annotations = {"dispatch-loadtest/production-listeners-unread": $unread} end') || die "run-job: could not render the Job"
  local items_json
  if ((has_files)); then
    local files_data='{}' idx files
    for idx in "${!found_flags[@]}"; do
      case ${found_flags[idx]}:${found_files[idx]} in
        neighbour-schema:* | neighbour-schema-* | github-fake-graphql-costs:* | *.gz)
          files_data=$(base64 -w0 <"${found_files[idx]}" | jq -Rs --arg k "${found_flags[idx]}" \
            --slurpfile files <(printf '%s\n' "$files_data") '. as $v | $files[0] | .data[$k] = $v') ||
            die "run-job: could not read ${found_files[idx]} for the Job's Secret"
          ;;
        *)
          files_data=$(jq --arg k "${found_flags[idx]}" --rawfile v "${found_files[idx]}" '.stringData[$k] = $v' <<<"$files_data") ||
            die "run-job: could not read ${found_files[idx]} for the Job's Secret"
          ;;
      esac
    done
    files=$(jq --arg name "$secretname" --arg ns "$NS" --arg runlabel "$RUN_LABEL" --arg run "$name" \
      '{apiVersion: "v1", kind: "Secret", type: "Opaque", metadata: {name: $name, namespace: $ns, labels: {($runlabel): $run}}} + .' <<<"$files_data") ||
      die "run-job: could not render the Job's Secret"
    items_json=$(jq -c --argjson job "$job" '[., $job]' <<<"$files")
  else
    items_json=$(jq -nc --argjson job "$job" '[$job]')
  fi
  if [ -n "$items_path" ]; then
    items_json=$(base64 -w0 <"$items_file" | jq -Rsc --arg name "$itemssecret" --arg ns "$NS" --arg runlabel "$RUN_LABEL" --arg run "$name" --slurpfile rest <(printf '%s\n' "$items_json") \
      '[{apiVersion: "v1", kind: "Secret", type: "Opaque", metadata: {name: $name, namespace: $ns, labels: {($runlabel): $run}}, data: {"mix-items": .}}] + $rest[0]') ||
      die "run-job: could not read $items_file for the items' Secret"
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
  ((has_files == 0)) || what+=" and its Secret $secretname"
  [ -z "$items_path" ] || what+=" and its Secret $itemssecret"
  jq '{apiVersion: "v1", kind: "List", items: .}' <<<"$items_json" | kube create -f - >/dev/null ||
    die "run-job: kubectl create of $what in $NS failed (above); an object of that name already there is not replaced"
  printf '%s\n' "$name"
}

cmd_start() {
  parse "namespace run reuse-copy private-projects public-projects migrate-deadline unindexed-documents" "" "$@"
  positional 0 "no positional arguments"
  local file=${OPT[reuse-copy]:-}
  [ -n "$file" ] || die "start: --reuse-copy <copy.json> is required: the finished copy's copy.json"
  [ -f "$file" ] || die "start: --reuse-copy '$file' is not a file"
  reuse_unindexed_fits "$file"
  private_projects_check start
  use_run
  require_own_issuer
  public_projects_check start "${OPT[public-projects]:-}" "$file" "$(state '.cloudsql.instance // empty')"
  file_search_fits "start --reuse-copy" "$(run_settings)" "$file" "bring the run up with up"
  reuse_copy_run "$file"
}

reuse_copy_run() {
  local file=$1 file_copy_id
  file_copy_id=$(jq -er '.copy_id | strings | select(length > 0 and (index("\u0000") == null)) | . + "."' "$file") ||
    die "start --reuse-copy: $file holds no nonempty string copy_id without NUL bytes; it is no copy.json of a finished copy"
  file_copy_id=${file_copy_id%.}
  ensure_daemons
  put_loadgen
  copy_guard "start --reuse-copy" ", so no Dispatch was scaled up; its message is $(message_place)"
  reuse_check_complete "$file_copy_id" "" "$(jq -r 'if .ready_at == null then "" else "-upkeep-counted " end' "$file")"
  state_set '.copy_image_migrated = $image' --argjson image "$(jq -r '.image_migrated // false' "$file")"
  runner_exec mkdir -p "$COPY_DIR" || die "start --reuse-copy: mkdir $COPY_DIR in the runner failed"
  runner_put "$file" "$COPY_DIR/copy.json"
  note "start --reuse-copy: copy $file_copy_id is complete on the run's database; starting the copy's listeners and Dispatch"
  github_fake_start
  [ "$CMD" != shape ] || shape_targets_check # after the pull request heads that github_fake_start writes, which the mix reads
  start_copy
  [ -z "$(state '.from_snapshot // empty')" ] || snapshot_probe_projects "$file"
  note "start --reuse-copy: finishing the seed on copy $file_copy_id (loadgen seed-finish)"
  copy_detached reuse-seed-finish "$COPY_SEED_FINISH_SECONDS" "loadgen seed-finish" "$(seed_finish_script reuse-seed-finish)"
  copy_migrate_stage
  note "start --reuse-copy: the copy's Dispatch is up on copy $file_copy_id; cluster.sh replay-mix (or tenfold) can run now"
}

reuse_check_complete() {
  local copy_id=$1 who=${2:-start --reuse-copy} script private=${OPT[private-projects]:-} flag=${3:-} delete_words accept own
  accept=${OPT[accept-scrub-rules]:-$(state '.scrub_rules.accepted // empty')}
  [ -z "$accept" ] || flag+="-accept-scrub-rules $accept "
  copy_load_state
  delete_words=$(copy_delete_words) || exit 1
  public_projects_put
  # shellcheck disable=SC2016 # expanded by the runner's sh
  [ -z "$private" ] || flag+='-private-projects "$2" '
  # shellcheck disable=SC2016 # expanded by the runner's sh
  script=$(copy_script "" dispatch -check-complete "$PUBLIC_PROJECTS_FLAG$flag"'-copy-id "$1"' "")
  runner_check "$who: checking copy $copy_id is complete on the run's database (loadgen copy -check-complete)" \
    "$who: copy $copy_id is not a complete copy on the run's database" \
    ": a foreign or unfinished copy, one that other privacy rules or other private projects scrubbed, or one with a project that is not public in production now, is refused and no Dispatch is scaled up; its message is $(message_place), and $delete_words" \
    "$script" "$copy_id" "$private"
  [ -z "$accept" ] || {
    own=$(runner_exec /work/loadgen scrub-rules) && [[ $own =~ ^[0-9a-f]{64}$ ]] ||
      die "$who: loadgen scrub-rules printed no digest of this load test's own privacy rules, so the report could not name them"
    state_set '.scrub_rules = {accepted: $accepted, own: $own}' --arg accepted "$accept" --arg own "$own"
  }
  scrub_record "$copy_id"
}

scrub_record() {
  # shellcheck disable=SC2016 # $c is jq's variable
  state_set '.checked_copy = $c' --arg c "$1"
}

made_up_data() {
  ! state_is '.made_up_template != null' || return 0
  state_is '([.restore, .copy, .from_snapshot, .raw_snapshot] | all(. == null)) and (.database // "incluster") == "incluster"' || return 1
  [ "$(psql_at dispatch 'select exists (select from projects)')" = f ]
}

production_copy_check() {
  local cmd=$1 copy_id record settings
  ! made_up_data || return 0
  copy_id=$(state '.checked_copy // empty') || die "$cmd: reading the run's copy from state.json failed, so no server was started or stopped"
  [ -n "$copy_id" ] ||
    die "$cmd: run $RUN holds production's data and no copy that this run made or checked, so no server was started or stopped; run cluster.sh copy or start --reuse-copy first"
  put_loadgen
  reuse_check_complete "$copy_id" "$cmd"
  record=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json") ||
    die "$cmd: reading the copy's record $COPY_DIR/copy.json in the runner failed, so no server was started or stopped"
  case $cmd in
    redeploy | rollout | roll) settings=$(state '.dispatch_env // {}') ;;
    *) settings=$(run_settings) ;;
  esac
  file_search_fits "$cmd" "$settings" <(printf '%s\n' "$record") "bring the run up with up"
}

cmd_tenfold() {
  local args=("$@")
  dispatch_env_split "$@"
  graph_bound_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  parse "$UP_VALUE_FLAGS dump-bucket dump-prefix dump-key-secret dump-manifest-sha256 restore-service-account jobs multiple baseline-documents baseline-comments baseline-asks private-projects recovery-point build-start reuse-copy seed-multiple seed-image name title-check-accept index-allowance migrate-image take-over snapshot-class snapshot-ends snapshot-ends-reason from-snapshot copy-record dump-claim accept-dump accept-dump-reason $REPLAY_MIX_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS seed search-replace-missing snapshot hold-before-window hold-meaning-fill" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  [ -z "${OPT[snapshot]:-}" ] || OPT[snapshot-class]=${OPT[snapshot-class]:-$SNAPSHOT_CLASS_DEFAULT}
  [ -n "${OPT[snapshot-class]:-}" ] || [ -z "${OPT[snapshot-ends]:-}${OPT[snapshot-ends-reason]:-}" ] ||
    die "tenfold: --snapshot-ends and --snapshot-ends-reason are of the snapshot that --snapshot or --snapshot-class takes"
  [ -n "${OPT[from-snapshot]:-}" ] || [ -z "${OPT[copy-record]:-}${OPT[hold-meaning-fill]:-}" ] ||
    die "tenfold: --copy-record and --hold-meaning-fill are of a copy that --from-snapshot starts from"
  [ -z "${LOADTEST_TENFOLD_WINDOW:-}" ] || held_window_options
  local record=${OPT[copy-record]:-} record_words="--copy-record '${OPT[copy-record]:-}'"
  [ -z "$record" ] || snapshot_record_state "$record" >/dev/null ||
    die "tenfold: $record_words is not the copy.json of a finished copy: it lacks a copy_id, finished_at, multiple, or a source with its kind, snapshot_time and build_started_at"
  local reuse=${OPT[reuse-copy]:-} name=${OPT[name]:-tenfold} database=${OPT[database]:-incluster}
  local private=${OPT[private-projects]:-} recovery=${OPT[recovery-point]:-} build=${OPT[build-start]:-} snapshot build_start=""
  local bucket=${OPT[dump-bucket]:-}
  local dump_flags="$bucket${OPT[dump-prefix]:-}${OPT[dump-key-secret]:-}${OPT[dump-manifest-sha256]:-}${OPT[restore-service-account]:-}${OPT[jobs]:-}"
  local seed=${OPT[seed]:-}
  local seed_multiple=${OPT[seed-multiple]:-} seed_image=${OPT[seed-image]:-}
  local mix=${OPT[mix]:-} rate=${OPT[rate-multiple]:-} sess=${OPT[session-multiple]:-}
  local hour=${OPT[mix-hour]:-} duration=${OPT[duration]:-} probe=${OPT[probe]:-}
  local write_from="" write_to="" seed_started seed_at seed_seconds copy_multiple load=false
  valid step "$name" || die "tenfold: --name '$name' may hold only letters, digits, '.', '_' and '-'"
  replay_mix_check_opts tenfold
  [ -n "${OPT[legion-sample]:-}" ] ||
    die "tenfold: --legion-sample FILE is required: its replay of production's day runs the Legion daemons' stand-in on that day's whole read lines"
  [ -z "${OPT[merges-per-day]:-}" ] || [ -n "${OPT[github-fake]:-}" ] ||
    die "tenfold: --merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake"
  if [ -n "$seed" ]; then
    [ "$database" = incluster ] ||
      die "tenfold: --seed writes the seed into the copy's Postgres pod (--database incluster, the default), not into --database $database"
    [ -z "$dump_flags" ] ||
      die "tenfold: --seed and --dump-bucket, --dump-prefix, --dump-key-secret, --dump-manifest-sha256, --restore-service-account and --jobs are two sources of the copy's data; give one"
    [ -z "$reuse" ] || die "tenfold: --seed makes a new copy, and --reuse-copy reuses a finished one; give one"
    [ -z "${OPT[multiple]:-}${OPT[baseline-documents]:-}${OPT[baseline-comments]:-}${OPT[baseline-asks]:-}$private$recovery$build${OPT[title-check-accept]:-}${OPT[accept-private-projects]:-}" ] ||
      die "tenfold: --seed copies the seed at --seed-multiple (default 1), with no private project, from the seed's own snapshot time; it takes no --multiple, --baseline-*, --private-projects, --recovery-point, --build-start, --title-check-accept or --accept-private-projects"
    seed_multiple=${seed_multiple:-1}
    [[ $seed_multiple =~ ^[1-9][0-9]*$ ]] || die "tenfold: --seed-multiple '$seed_multiple' is not a whole number >= 1"
    [[ ! ${OPT[background-multiple]:-} =~ ^[0-9]+$ ]] || ((OPT[background-multiple] <= seed_multiple)) ||
      die "tenfold: --background-multiple ${OPT[background-multiple]} writes each phase item to that many replicas, and --seed copies the seed at --seed-multiple $seed_multiple; give a --seed-multiple of at least ${OPT[background-multiple]}"
    [ -z "$seed_image" ] || valid image "$seed_image" ||
      die "tenfold: --seed-image '$seed_image' is not registry/repository@sha256:<digest>"
    [ -z "${OPT[dump-claim]:-}${OPT[from-snapshot]:-}${OPT[snapshot-class]:-}${OPT[take-over]:-}${OPT[hold-before-window]:-}" ] ||
      die "tenfold: --seed takes no --dump-claim, --from-snapshot, --snapshot-class, --take-over or --hold-before-window: its copy is made again in minutes"
    [ -n "${OPT[github-fake]:-}" ] && [ -n "${OPT[merges-per-day]:-}" ] ||
      die "tenfold: --seed stages stored pull requests for delivery reconcile's attribution pass in the window, which runs only on a copy with a GitHub App and delivery settings: give --github-fake and --merges-per-day"
    OPT[multiple]=$seed_multiple
    private=none
    OPT[private-projects]=$private
  else
    [ -z "$seed_multiple$seed_image" ] || die "tenfold: --seed-multiple and --seed-image belong to --seed"
    [ -z "${OPT[db-empty]:-}" ] ||
      die "tenfold: --db-empty is tenfold's own: it sets it for a restore of the dump's flags into a database outside the pod"
    [ "$database" = incluster ] || [ -z "${OPT[dump-claim]:-}${OPT[from-snapshot]:-}${OPT[snapshot-class]:-}${OPT[take-over]:-}" ] ||
      die "tenfold: --dump-claim, --from-snapshot, --snapshot-class and --take-over are of a copy in the Postgres pod, not of --database $database"
    [ "$database" = incluster ] || [ -z "${OPT[hold-before-window]:-}" ] || [ -n "$reuse" ] ||
      die "tenfold: --hold-before-window with --database $database holds a run on a finished copy, so it needs --reuse-copy"
    case $database in
      incluster)
        db_readings_seed_only tenfold
        [ -z "$reuse" ] || die "tenfold: --reuse-copy reuses a finished copy on a database outside the pod; the copy's Postgres pod is new in every run"
        [ -z "$recovery" ] || die "tenfold: --recovery-point is for a source no restore loaded; on the copy's Postgres pod the copy reads the restored dump's snapshot"
        [ -z "$build" ] || die "tenfold: --build-start is for a source no restore loaded; on the copy's Postgres pod the restore's start is the start of the copy's build"
        if [ -n "${OPT[from-snapshot]:-}" ]; then
          [ -z "$dump_flags${OPT[dump-claim]:-}${OPT[accept-dump]:-}${OPT[multiple]:-}${OPT[baseline-documents]:-}${OPT[baseline-comments]:-}${OPT[baseline-asks]:-}${OPT[source-size-gib]:-}${OPT[claim-multiple]:-}${OPT[pg-volume]:-}${OPT[snapshot-class]:-}" ] ||
            die "tenfold: --from-snapshot starts from a finished copy, so it takes no flag of the dump, the multiple, the claim's size or a new snapshot"
          valid pod "${OPT[from-snapshot]}" || die "tenfold: --from-snapshot '${OPT[from-snapshot]}' is no name of a VolumeSnapshot"
        else
          [ -z "${OPT[snapshot-class]:-}" ] || valid pod "${OPT[snapshot-class]}" || die "tenfold: --snapshot-class '${OPT[snapshot-class]}' is no name of a VolumeSnapshotClass"
          dump_check_opts tenfold
          if [ -z "${OPT[pg-volume]:-}" ]; then
            OPT[source-size-gib]=${OPT[source-size-gib]:-$SOURCE_SIZE_GIB_DEFAULT}
            OPT[claim-multiple]=${OPT[claim-multiple]:-$TENFOLD_CLAIM_MULTIPLE}
          fi
        fi
        ;;
      cloudsql)
        if [ -n "$dump_flags" ]; then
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
    [ -n "${OPT[github-fake]:-}" ] ||
      die "tenfold: production's data needs --github-fake. Each outside service production calls, including GitHub, must use a stand-in in the copy. Nothing was created."
  fi
  if [ -n "$reuse" ]; then
    [ -f "$reuse" ] || die "tenfold: --reuse-copy '$reuse' is not a file"
    [ -z "${OPT[multiple]:-}${OPT[baseline-documents]:-}${OPT[baseline-comments]:-}${OPT[baseline-asks]:-}$recovery$build${OPT[title-check-accept]:-}${OPT[index-allowance]:-}${OPT[migrate-image]:-}" ] ||
      die "tenfold: --reuse-copy takes the place of --multiple, the --baseline-* counts, --recovery-point, --build-start, --title-check-accept, --index-allowance and --migrate-image; give one or the other"
    private_projects_check tenfold
    public_projects_check tenfold "${OPT[public-projects]:-}" "$reuse" "${OPT[db-instance]:-}"
  else
    copy_check_opts tenfold true
    [ -n "$seed" ] || public_projects_check tenfold "${OPT[public-projects]:-}" "$record"
    private=${OPT[private-projects]}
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
  file_search_fits tenfold "$(given_settings)" "$reuse"
  [ -z "$reuse" ] || record=$reuse record_words="--reuse-copy '$reuse'"
  if [ -n "$record" ]; then
    reuse_unindexed_fits "$record"
    if [ -n "${OPT[background-multiple]:-}" ]; then
      copy_multiple=$(jq -er '.multiple | numbers' "$record") ||
        die "tenfold: $record_words records no multiple, which --background-multiple is held to"
      background_multiple_fits tenfold "$copy_multiple" "$record_words"
    fi
  elif [ -z "$seed" ] && [ "$COPY_MULTIPLE" != 0 ]; then
    background_multiple_fits tenfold "$COPY_MULTIPLE" "--multiple"
  fi
  [ -n "$seed" ] && [ -z "${OPT[background-multiple]:-}" ] || load=true
  webhook_rates_needed tenfold "${OPT[github-fake]:-}" "$load" "the run"
  replay_mix_validate_arms
  ci_lane_builds_check tenfold "${OPT[dispatch-commit]:-}"
  OPT[database]=$database
  if [ -n "${LOADTEST_TENFOLD_STEP:-}" ]; then
    held_step_run
    return
  fi
  hub_claim_inputs
  hub_claim_size
  HUB_CLAIM_GI=$HUB_NEED_GI HUB_CLAIM_WHY="; $HUB_NEED_WORDS"
  hub_claim_given tenfold "$HUB_NEED_GI" "$HUB_NEED_WORDS"
  note "tenfold: each hub claim is ${HUB_CLAIM_GI}Gi: $HUB_NEED_WORDS"
  if [ -n "${OPT[hold-before-window]:-}" ] || { [ -z "$seed" ] && [ "$database" = incluster ]; }; then
    held_run "${args[@]}"
    return
  fi
  RUN_TAKEN=""
  trap tenfold_exit EXIT
  exit_on_signal
  up_run
  [ -n "$seed_image" ] || replay_mix_hooks_check
  if [ -n "$reuse" ]; then
    reuse_copy_run "$reuse"
  else
    if [ -n "$seed" ]; then
      tenfold_seed "$seed_image"
      seed_started=$(jq -er .created_at "$RUN_DIR/seed.meta.json") || die "tenfold: seed.meta.json holds no created_at, the seed's start"
      seed_at=$(date -u -d "$seed_started" +%s) || die "tenfold: seed.meta.json's created_at '$seed_started' is not a time date reads"
      seed_seconds=$(jq -er '.seed_seconds | numbers | floor' "$RUN_DIR/seed.meta.json") ||
        die "tenfold: seed.meta.json holds no seed_seconds, the seed's length, whose end the copy records as its snapshot"
      snapshot=$(hold_at $((seed_at + seed_seconds + 1)))
      write_from=1970-01-01T00:00:00Z write_to=$snapshot
      note "tenfold: the copy's write targets are the seed's own events before $write_to, the seed's end, since the seed wrote none on the mix's day ($(jq -r .source.from "$mix"))"
    else
      if [ -n "$bucket" ]; then
        restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS"
        prepare_migrate
      fi
      snapshot=$(copy_snapshot tenfold)
      build_start=$(copy_build_start tenfold)
    fi
    copy_migrate_image
    copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "$private" false "$snapshot" "$build_start" "$write_from" "$write_to" "$(replay_reserve_seconds "$duration")"
  fi
  tenfold_visibility "$probe"
  jq -n --arg at "$(utc_now)" '{completed_at: $at}' >"$RUN_DIR/$TENFOLD_COPY_DONE" || die "tenfold: writing $TENFOLD_COPY_DONE failed"
  replay_mix_run "$name" "$mix" "$rate" "$sess" "$hour" "$duration" "$probe"
  down_run
  RUN_TAKEN=""
}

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

tenfold_hold() {
  local file=${LOADTEST_HOLD_ON_FAILURE:-}
  { [ -n "$file" ] && [ -e "$file" ] && jq -e '.completed_at' "$RUN_DIR/$TENFOLD_COPY_DONE" >/dev/null 2>&1; } || return 0
  note "tenfold: stopped with status $1 after the copy was done; run $RUN stays up while $file is there, so cluster.sh replay-mix can take the step again"
  trap 'rm -f -- "$file"' TERM INT HUP
  while [ -e "$file" ]; do
    sleep 2 &
    wait "$!" || true
  done
}

tenfold_exit() {
  local rc=$?
  trap - EXIT
  replay_writers_cancel
  outbox_watch_end
  replay_deleted_watch_cancel
  replay_pod_clocks_cancel
  dispatch_rank_cancel
  checker_tmp_remove
  if [ -n "${RUN_TAKEN:-}" ]; then
    tenfold_hold "$rc"
    note "tenfold: exiting with status $rc; tearing run $RUN down"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "tenfold: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  fi
  exit "$rc"
}

# shellcheck source=packages/envoy/loadtest/cluster/scratch.sh disable=SC1091
source "$here/scratch.sh"

# shellcheck source=packages/envoy/loadtest/cluster/recall.sh disable=SC1091
source "$here/recall.sh"

# shellcheck source=packages/envoy/loadtest/cluster/shapes.sh disable=SC1091
source "$here/shapes.sh"

# shellcheck source=packages/envoy/loadtest/cluster/failover.sh disable=SC1091
source "$here/failover.sh"

scratch_delete_exit() {
  local rc=$? stopped
  trap - EXIT
  checker_tmp_remove
  replay_prewarm_stream_end
  after_hour_streams_end
  if stopped=$(server_log_stopped); then
    note "$CMD: the log of $stopped"
    ((rc != 0)) || rc=1
  fi
  if [ -n "${RUN_TAKEN:-}" ]; then
    if [ "$CMD" = shape ]; then
      note "shape: exiting with status $rc; the files that its steps wrote go to the Job's log before the teardown"
      isolated run_files_save
      ((ISOLATED_RC == 0)) || note "shape: the handover of the steps' files ended with $ISOLATED_RC; the teardown goes on"
    fi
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
  if (($# >= 2)) && [ "$CMD" != run-job ] && [ "${*: -2:1}" = --log-run ]; then
    LOADTEST_LOG_RUN=${*: -1}
    set -- "${@:1:$#-2}"
  fi
  case $CMD in
    up) cmd_up "$@" ;;
    seed) cmd_seed "$@" ;;
    step) cmd_step "$@" ;;
    series) cmd_series "$@" ;;
    soak) cmd_soak "$@" ;;
    db-size) cmd_db_size "$@" ;;
    redeploy) cmd_redeploy "$@" ;;
    roll) cmd_roll "$@" ;;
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
    end-run) cmd_end_run "$@" ;;
    all) cmd_all "$@" ;;
    hold) cmd_hold "$@" ;;
    next) cmd_next "$@" ;;
    snapshot) cmd_snapshot "$@" ;;
    run-job) cmd_run_job "$@" ;;
    start) cmd_start "$@" ;;
    probe-visibility) cmd_probe_visibility "$@" ;;
    tenfold) cmd_tenfold "$@" ;;
    instance) cmd_instance "$@" ;;
    catalog) cmd_catalog "$@" ;;
    recall)
      if [[ " $* " == *" --check-stage "* ]]; then cmd_recall_prepared "$@"; else cmd_recall "$@"; fi
      ;;
    prepare) cmd_prepare "$@" ;;
    seed-fetch) cmd_seed_fetch "$@" ;;
    seed-carry) cmd_seed_carry "$@" ;;
    shape) cmd_shape "$@" ;;
    derive) cmd_derive "$@" ;;
    calibrate) cmd_calibrate "$@" ;;
    failover) cmd_failover "$@" ;;
    _heartbeat) cmd__heartbeat "$@" ;;
    _sampler) cmd__sampler "$@" ;;
    *) usage ;;
  esac
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
