# Envoy delivery harness (`loadtest/envoyload/`)

This package is the Envoy delivery harness: a Job in the build farm's `builds` namespace that runs any build of Envoy's programs against a three-server NATS cluster of its own, puts a versioned profile of production's load on it, makes stated events and planted faults, and writes its counts, times and NATS reads to durable storage.
It never runs in an issue pod and never loads production.

This README is the harness's interface: the run file, the event catalogue, the checks, the profiles file, the results and the corpus manifest.
It says what each command and file does, not that a command ran.

- **The existing load test is apart.**
  `loadtest/README.md` describes the Dispatch outage load on one machine (`loadgen run`, `stack.sh`, the cluster copy and the deployment's virtual machines).
  This harness changes none of it.
  It shares the `loadgen` binary, whose `envoy-*` subcommands it adds to the switch of `loadtest/main.go`, and the relay frame reader of `loadtest/listenerclient`.

- **The `envoy-*` subcommands are those of `loadtest/main.go`.**
  `go run ./loadtest` with no argument, from `packages/envoy`, prints each with the form of its flags, and `loadtest/README.md` lists what each does.

- **The harness drives today's listener.**
  It drives the listener's HTTP registration and its relay frames, at any build by digest or commit.
  It claims no coverage of a native NATS session path.
  A driver of another session path implements the interface `Sessions` (`sessions.go`), the only session interface the workload and the events call ("Interfaces other work reuses").

- **The counters it proves come from two other changes.**
  This README calls them the delivery change (delivery outcomes, refusals, consumer and restart counts, the relay log records, the probe and the alert rules) and the traffic change (the recipient histogram, the traffic, census and JetStream API series, and the service durables' counts).
  The harness binds to the names in the code at its head, never to the names this README gives them.
  So it does for the settings this README names as theirs: the delivery change's relay log setting `ENVOY_RELAY_LOG`, its rules files under `packages/envoy/alerts/` and its `promtool` row of `.github/ci-tools.yaml`, and the traffic change's inbox prefix settings `ENVOY_INBOX_PREFIX` and `DISPATCH_NATS_INBOX_PREFIX` and its `bus.SubjectFamily`.

- **R1 to R10 are the requirements of the harness's specification.**
  R3 is the events, counts and planted faults, R4 the NATS memory and latency reads, R5 the durable results, R7 the webhook replay, R8 the drive events and R10 the JetStream API audit tally.

The harness has two sides.
Side A, which this README covers, is the Job, the profiles, the events and faults, the reads, the API audit tally, the replay, the drives and the results.
Side B is the comparison of the two changes' counters with the harness's own counts, the probe and its alerts.
Side B's makers, checks, comparator and its `comparison` field contract go in `COUNTERS.md` in this directory, which side B writes; this README holds none of them.

## Interfaces other work reuses

| Interface | Where | What it holds |
| --- | --- | --- |
| The run file | "The run file", below; `runs/*.yaml` | the builds, phases, profile version, scale or steps, axis multipliers, events, fault, settle bound, executor and expected failures; `driver` names the session driver, `listener` or `native` |
| The profiles file | `profiles.yaml` and `loadgen envoy-profiles` ("The profiles file") | every axis with its measure; the resolver's schedule names sessions, follows, sends and answers, never a transport |
| The session driver | `sessions.go`, the interface `Sessions` ("The session driver") | the workload and the events call only it; `sessions_listener.go` is the listener's implementation and `sessions_native.go` the native path's, whose session operations all go through `NativeSessionOps` ("The native driver") |
| The event catalogue | `events.go` and the catalogue below, between its markers | the events, planted faults and drive events of side A |
| The probe and its control | `workload.go`, the interface `ProbeControl` and `EventContext.Probe` ("The probe") | the probe the driver starts beside a listener, its settings and identities, and the control through which a maker or a hook reads a generation's output, kills it and starts the next |
| The observer driver handle | `workload.go`, `LoadDriver` and `DriverView` ("The observer driver handle") | the six moments of a load run at which registered hooks run, the driver reads, the registration pause, the reader cases' driver-held parts, operation clients and the interposition in a `gauge_binding_expiry` run's listener NATS path |
| Session identity sources | `workload.go`, `RegisterSessionIdentitySource` ("Session identity sources") | the sessions another side's makers start during a run, reserved by prefix before any server starts: each reserved id's NATS user, the refusals before authorization is written, and the pool that gives each id to one session |
| The results record | `testdata/results-v1.schema.json` and `loadgen envoy-judge` ("Results") | the offered load by axis, the counts, times and reads, the build identities and the verdict records |
| The corpus manifest | `testdata/corpus-manifest-v1.schema.json` ("The corpus manifest") and the generator's own form ("The generator's corpus") | the deliveries a replay sends: the fixture corpus in version 1, the generator's corpus as the generator writes it |
| The Job, the cluster and the builds | `loadgen envoy-job`, `loadgen envoy-node`, `loadgen envoy-replica`, `loadgen envoy-proxies` and `build.go` ("Where a run runs") | any program by digest or commit, with its settings, against the cluster of `nats/values.yaml` |

## Where a run runs

Each run is one Job, with one pod, on the build farm's MultiKueue manager, in namespace `builds`.
The build farm's heavy-work procedure, which the deployment repository documents, is the authority on its fields, its admission and its sizing; the steps below follow it.

- **One pod, no Kubernetes API.**
  The pod holds no service-account token and makes no `exec`, as `internal/dispatch/legion/legionbench/r8.yaml` runs one.
  Its main container `driver` builds every program, then writes `/work/bin/ready` on the pod's shared `emptyDir`; the containers `nats-0`, `nats-1` and `nats-2` each start `loadgen envoy-node` once that file exists.
  No init container runs, so the pod is Ready when its containers start.
  No two harness pods share a node: each Job's required pod anti-affinity keys on `<label domain>/kind: envoy-harness` and the node's host name, since two runs on one node slowed each other's session registrations about fourfold.
  A deciding run's pod (`native.deciding`, "The native run files") shares its node with no other build pod, since build pods of several namespaces share these nodes: its one term matches each pod that carries the Job controller's `batch.kubernetes.io/job-name` label, in every namespace (`namespaceSelector: {}`), and the scheduler holds an existing pod's required anti-affinity against each pod it places later, so no later Job's pod joins it either.
  The term takes Job pods alone, since one that matched every pod would match each node's DaemonSet pods and leave the pod no node.
  A smoke's pod keeps only other harness pods off its node.

- **A native run is one pod of every container.**
  The build farm's `builds` namespace gives a build pod no ingress and no egress to the cluster's pod network (its NetworkPolicy `isolation`), so no pod of a run could reach another; a native run's Job therefore holds every container in its one pod, which share the pod's network and its `emptyDir`.
  Beside `driver`, the pod holds `nats-0`, `nats-1` and `nats-2`, one container `route-proxies`, and one container `fanoutproto-<i>` for each replica of the measured `native_inputs.replicas`, which starts `loadgen envoy-replica` once `/work/bin/ready` exists; the supervisor starts the replica's program only on the driver's request.
  Each NATS container starts `loadgen envoy-node` with its control directory under the work volume, and the driver writes its config and auth files there, as on the listener; every server listens on loopback, on ports of its own.
  The pod template pins the Job to the run's worker with the annotation `<label domain>/cluster: <worker>` (`-worker`, never a label), the Job carries Kueue's `kueue.x-k8s.io/wait-for-pods-ready` at 1800 seconds (`NativePodReadyBound`), and it carries no queue label.
  One pod stands in one zone, so it cannot spread its servers as production's hub does across three; each server's route to a peer instead dials a delay proxy of that ordered link, which adds production's round trip of that link (`routeProxyConfig`), and each server advertises a port where nothing listens, so no route learned from gossip skips a proxy.
  Every route proxy runs in the `route-proxies` container, never in a NATS container, so no proxy takes CPU from a server's production limits: the driver writes each server's route proxy file to that container's control directory, `/work/control/route-proxies/route-proxy-<server>.json`, before `/work/bin/ready`, and its `loadgen envoy-proxies` starts every file's proxies once that file exists and answers the driver's requests there, as `envoy-node` does; the NATS containers run no proxy.
  The render reads production's round trip of each link ("A native run's NATS image and delay") and production's hub and listener with the issue pod's own `kubectl` (`ReadProductionSpread`).
  `loadgen envoy-job launch -manifest <file>` reads production's hub again, with the version each hub server's `nats` container's image tag names, and refuses, submitting nothing, a run whose NATS version is not production's; it writes that reading to `cluster/production.json` under the run's folder in the bucket (`ClusterPrefix`), where `ReadAttemptState` reads no attempt, and only then submits the run's first attempt, a Job, reads its Workload on the manager and its pod's Ready time and node on the worker until the pod is Ready, Kueue evicts the Workload or the bound has passed, then the node's zone, compute class, machine type and creation time, and writes them to the attempt's folder, `cluster/jobs/<Job>/admission.json` (`attemptFolder`), with how the Job waited for its node ("The wait for a node"); where it refuses the attempt's node, it submits the run's next attempt ("The attempts of a run").
  The driver refuses to start a run whose `cluster/production.json` is missing or names another version than the run's, and its record's `cluster` section is there from the run's start: `cluster.native_jobs` holds the pod, production's readings, the route delays, each route's measured round trip, each reach, the launcher's admission record of the run's own attempt and its readings of the other pods on that attempt's node during the run ("The node and its neighbours"), each part as read before any failure ("R3: counts, times and reads").
  A run rendered with `-gate-only` stops after the gate: once its servers serve, the driver reads each server's routes (`/routez`), reaches each server's client and cluster ports, each of its route proxies and its control directory itself, and has each replica's supervisor reach them directly and the client port through the replica's proxy; it records each reach in `cluster.native_jobs.reach` and ends before the broker, any program and any phase.

- **The image.**
  Every container runs the Legion worker image by its index digest, which carries Go, Bun, `nats-server`, PostgreSQL with pgvector and pg_textsearch, `jq` and `yq`; Dispatch's search migration needs pg_textsearch, which the harness's Postgres preloads.
  Tools the image lacks run pinned through `go run`: `github.com/google/go-containerregistry/cmd/crane@v0.22.1` for `crane export`, and `github.com/nats-io/natscli/nats@v0.5.2` for the spike's stream backup and restore capture (`spike.sh`).
  Prometheus comes from the release archive that the `promtool` row of `.github/ci-tools.yaml` names, checked against that row's digest: the harness sets no second pin.

- **The build class, and a node of another family refused.**
  The pod selects the compute class `build-nosandbox-c4d`, which takes C4D on demand first, each C4D priority a named size with no local SSD, so a run draws on no local-SSD quota and its emptyDir lies on the node's boot disk; where no C4D machine can be had, the class falls back to N4D, C3D, N4 and C4N.
  No selector holds the pod to C4D: the manager's admission policy refuses `cloud.google.com/machine-family` and `node.kubernetes.io/instance-type` beside a compute class on the worker, as a node selector or a required node affinity alike.
  A timing run measures only on C4D, since the benchmark compares its runs' times, which another family's processors and disks would change, so a fallback node is refused, never measured: the launcher refuses it as soon as the scheduler places the run's pod on it, before the pod's containers start, and deletes the Job ("The machine type").
  The pod runs unsandboxed, so each NATS container and each replica's container has cgroup v2 files of its own (`memory.current`, `memory.stat`, `memory.max`, `memory.events`, `cpu.max`, `cpu.stat`) and the drives see real kernel socket queues.
  It runs on demand, so no reclaim cuts a timed run.

- **Default allocations.**
  `envoy-job render` uses `job.yaml.tmpl`'s default resource requests and limits, except each NATS container's memory (below) and a native run's NATS and replica containers (below).
  `size.<label-domain>/source` and each container's sizing JSON identify these as `default-allocations`; the sizing JSON of a native run's NATS and replica containers names them as the deciding run's recorded limits.
  The render does not read the build farm's live kind measurements.
  The annotations record allocation provenance, not a measurement or capacity result.
  Use the run's measured resource and workload results to assess whether its allocations suffice.

- **NATS memory.**
  Each NATS container's memory request and limit is the run file's `nats.memory`, production's `10Gi` by default: the deployed clustered hub runs each server at a 10 GiB limit.
  Each server runs under `GOMEMLIMIT` by the hub's rule for that memory, ⌊80%⌋ of it in whole MiB (`8192MiB` for `10Gi`; `infra/README.md`, "Sizing"); the container sets it, and `envoy-node` starts `nats-server` with its own environment.
  A run file sets more only with the run whose cgroup peak it is sized from ("Top-level fields"), and never less.
  The record keeps the memory, the CPU limit and the `GOMEMLIMIT` each container ran with, read from it ("R3: counts, times and reads").

- **A native run's limits.**
  The deciding fan-out benchmark records its NATS and replica limits as inputs, so a native run's containers run at those alone, each request equal to its limit (`nativeNATSCPU` and `jobReplicaCPU` with their memories in `job.go`).
  Each NATS server's container runs at 5 CPU and `32Gi`, under the hub's `GOMEMLIMIT` for it, `26214MiB`; a native run file that sets another `nats.memory` is refused.
  Each server's JetStream `max_file_store` follows the clustered hub's rule for the run's stream byte limits (`infra/gcp/clusteredhub.go`): ⌈(1.1 × the sum of ENVOY_NOTIFICATIONS', ENVOY_MAILBOXES' and ENVOY_CONTROL's limits + 1 GiB) / 1 GiB⌉, 32 GiB for the measured file's limits of 9,465 MiB, 19,192 MiB and 14 MiB, in place of the chart's 2 GiB, which cannot hold the three streams; the pod's work volume holds the three stores beside the driver's 16 GiB, and each NATS container's ephemeral storage, request and limit, its store beside its own 4 GiB; the record holds all three (`cluster.native_storage`).
  Each replica's container runs at 2 CPU and `8Gi`, with no ephemeral storage and no `GOMEMLIMIT`, which the inputs do not name; the run measures each layout against 60% of these limits, and a layout above that mark is the run's result, never a reason to raise them.
  The `route-proxies` container runs at 2 CPU and `1Gi`, request equal to limit, a provisional size until a run's measured CPU of the container (`processes[].proxy_container`) sizes it.
  The pod's containers request 25 CPU and 119 GiB with two replicas: the driver's 4 and `6Gi`, three NATS containers' 15 and `96Gi`, the route proxies' 2 and `1Gi`, two replicas' 4 and `16Gi`, every request equal to its limit, which a C4D node of 32 cores or more holds: GKE reserves 6% of the first core, 1% of the second, 0.5% of the next two and 0.25% of each above four, which gives a `c4d-highmem-32` 31.85 CPU, the 47.81 of a `c4d-highmem-48` and the 63.77 of a `c4d-standard-64` read from nodes, less about 0.66 CPU of the node's own daemons; the manager's server dry run and the launcher's admission record show which size the class gives it.

- **A native run's NATS image and delays.**
  A native run's servers run `testnats.HubImage` by default, the clustered hub's next image, `nats:2.15.4-alpine`, on which the fence proof runs too (`-nats-image` and `-nats-version` override it); the launcher and the driver refuse a run whose version is not the one each of production's hub servers runs, read at the run, and the record holds that reading beside the version the run ran (`cluster.native_jobs.production`), with each hub server's JetStream store: the claim of the one persistent volume its `nats` container mounts, the claim's storage class and capacity, and that class's provisioner and disk type (`production.nats[].store`), which a run's emptyDir on the node's boot disk stands beside.
  Each replica's supervisor puts a proxy between fan-out and each NATS server, on a loopback port of the pod, which adds no delay: it relays each chunk as it reads it, in the order read, and keeps fan-out's requests for the run's trace (`DelayProxy`, "The native driver"), so every phase, the load phases among them, measures fan-out against servers as near as the pod's loopback.
  Each route link carries production's own round trip of that link: the render reads, in the project the metadata server names and with its token, Cloud Monitoring's PromQL `histogram_quantile(0.5, sum by (pod_name, remote_zone, le) (rate(networking_googleapis_com:pod_flow_rtt_bucket{namespace_name="envoy",pod_name=~"envoy-nats-[0-9]+",remote_namespace="envoy",remote_workload="envoy-nats"}[1d])))`, GKE's round trip of each TCP flow from one hub NATS pod to the hub pod in another zone over the last day (`ReadProductionRouteRTT`).
  The rig's `nats-<n>` stands for production's `envoy-nats-<n>`, in order, so the route from `nats-i` to `nats-j` carries the median of `envoy-nats-i`'s flows to `envoy-nats-j`'s zone; the render refuses a run that lacks a positive reading of any ordered link, stages the reading into the run file as `native.route_round_trip`, and refuses a committed run file that writes one.
  The record holds the reading, with its query, window and mapping (`cluster.native_jobs.production_route_rtt`), and each route's round trip as its server's `/routez` read it (`cluster.native_jobs.routes`), with the link it crosses, from the server that dialed it to the one whose proxy it crosses (`from`, `to`), that link's reading (`set_ms`) and how far above it the route measured (`over_ms`).
  Production's reading is a day's median of a link's flows and a route's is one PING and PONG through two servers, so the gate compares like with like: each link's routes' median may be at most 0.15 ms above the link's reading, and no route below it (`routeGate`, `nativeRouteRTTOver`); the record holds each link's median, most and excess (`cluster.native_jobs.links`).
  Go's timer wakes on whole milliseconds, so it cannot hold a route's quarter millisecond: a route proxy sleeps each chunk's wait on a timerfd of its direction for the part that such a sleep is expected to end within, and spins the rest (`shortSleeper`), so on a node's kernel most of a wait sleeps, and under gVisor, whose short sleeps often end a millisecond late, most of it spins.
  The spin is CPU of the `route-proxies` container, never of a NATS container, so its process record holds the container's `cpu_usage_usec` beside the time its proxies had spun (`proxy_spin_ns`), each over each step's windows as well as at the last read, and `outside_server_limits: true` (`processes[].proxy_container`), and each server's container CPU is the server's and its node's alone.

- **Dispatch and its Postgres.**
  A run whose profile has a question-map rate above 0 runs Dispatch's server, with a PostgreSQL of its own in the pod and a seed.

- **Native proofs and captures are Jobs too.**
  A capture of a real program's output and every native Go proof run as a Job with `executor: external_test` ("External tests").
  Such a Job initializes its own Unix-socket-only PostgreSQL under its work directory, installs pgvector, and gives that DSN to the test instead of any inherited `LEGION_TEST_PG_DSN`.
  The recorded Postgres supervisor stops its server on finalization, including when setup fails; a native test that starts its own NATS server runs it inside the Job, never against the profile cluster.
  Neither ever reads the issue pod's sessions database or any shared database, and neither runs in the issue pod.

- **The machine type.**
  The pod reads no node label.
  The submitter reads the node's machine type from outside while the pod runs, with the two commands in `r8.yaml`'s header, and records it with the run's result.
  A native run's launcher reads the node's compute class, machine family and machine type as soon as the scheduler places the run's pod, before its containers start, and the record keeps them (`cluster.native_jobs.admission`).
  A timing run measures only on C4D, whose machine types start `c4d-` (`timingMachineErr`): where the node's is another, the launcher refuses it there, on every run, deletes the Job on the manager so that nothing of the run starts on that node, keeps the refusal with the refused node's machine family and type, when it refused it and the time the run lost from the attempt's submission (`refusals`), and submits the run's next attempt ("The attempts of a run"); the driver fails the end of a record whose admission record is missing or names such a node, so the record is no complete measurement; and the judge refuses such a record, since a Job runs the driver of its own harness commit while the judge runs from the operator's checkout.

- **The node and its neighbours.**
  The launcher keeps, in the attempt's `cluster/jobs/<Job>/admission.json`, the node's disks as its labels and status show them: the boot disk's type and size in GB (`cloud.google.com/gke-boot-disk` and `cloud.google.com/gke-boot-disk-size`), whether its ephemeral storage is on local SSD (`cloud.google.com/gke-ephemeral-storage-local-ssd`) and that storage's capacity (`jobs[].node_disks`).
  It keeps each NATS server's store as the Job declares it: its directory under the driver's work directory, the container's mount that holds it, that volume's kind, medium and size limit, and the disk that backs it, the node's boot disk or local SSD for an emptyDir of default medium (`jobs[].nats_stores`).
  It reads the other pods on the node, each with its namespace, name and CPU request, its containers' requests summed, the kind of its controlling owner and the Job its `batch.kubernetes.io/job-name` label names, at the launch's end (`jobs[].node_pods`), and then every `-watch`, 5 minutes by default, until the Job ends, writing each reading to `cluster/jobs/<Job>/node-pods/<sequence>.json`, which the driver of that attempt reads into the record at its end (`cluster.native_jobs.node_pods`); so `envoy-job launch` runs as long as the run.
  It reads the manager's Job every 5 seconds, so that it notices the Job's end within that time, and ends its watch at the first read that answers complete, failed or not found: a Job not found before a read answered complete or failed was deleted, and a run whose Job was deleted never reads as complete.
  It writes how the watch ended to `cluster/jobs/<Job>/node-watch.json` (`$defs/node_watch` in the results schema): `complete`, `failed`, `deleted`, `refused` where a reading of a deciding run's node held another build pod, with that refusal ("The attempts of a run"), or `unended` where one `-watch` past the Job's active deadline from its admission passed first, when, the last state it read of the Job and when, and how many readings it wrote and reads failed.
  The Job ends after the driver writes the run's record, so no record holds that end; `envoy-job launch` prints it and fails for every end of the run's last attempt but `complete`.
  The issue pod's `kubectl` routes no read of pods by node, so it answers from the cluster the pod runs in, the worker of a run pinned there.
  The judge refuses a deciding run's record whose readings hold a Job's pod of any namespace, by its owner or its label, naming it, its Job, its CPU request and when it was read, and one with no reading at the launch's end or none during the run (`decidingNodeErr`); a DaemonSet's pod and a static pod are listed but do not count.
  The launcher refuses such a node itself at each of its readings ("The attempts of a run"), and the judge's refusal still holds a record whose node took another build pod that a reading of the launcher missed.

- **The wait for a node.**
  A native run's Job can wait long for its node while a capacity cooldown or a lack of capacity holds the class's machines off.
  So each attempt's `cluster/jobs/<Job>/admission.json`, written however the attempt's launch ends, keeps what shows that wait (`cluster.native_jobs.admission`):
  how the launch ended (`end`: `ready`; `refused`, where the launcher refused the attempt's node ("The machine type", "The attempts of a run"), or the run's bound passed after a refusal with no attempt Ready; `evicted`, where Kueue evicted the Workload before its pod was Ready, which ends the launch then; or `timed_out`, where the bound passed with no refusal);
  each state of the Workload's conditions that a read on the manager answered at each poll, in the order first read, so that an admission, an eviction and a requeue each keep their time, with Kueue's requeue state and evictions from the last read and the worker MultiKueue placed it on (`jobs[].workload`);
  each event of the Job's pods, its Workload and the Job, with its reason, message, reporting component, count and first and last time (`jobs[].events`);
  the compute class's conditions and each of its priorities', where GKE says why it scales up no machine, such as an active capacity cooldown, read at the launch's end (`compute_class`);
  and the node of the Ready pod, or where no pod was Ready of one the scheduler placed, with when that node was created (`jobs[].node`, `jobs[].node_created_at`).
  The issue pod's `kubectl` routes no read of events or of a compute class, so it answers both from the cluster the pod runs in, which is the worker of a run pinned there, as it answers the launcher's read of the node; the manager's side of the wait is the Workload's conditions.

- **The attempts of a run.**
  The launcher refuses an attempt's node, deleting its Job, for one of two reasons (`refusals[].reason`): on every run, a node of another family than C4D, as soon as the scheduler places the pod there (`machine_family`, "The machine type"); and on a deciding run (`native.deciding`), a node that holds another build pod, a Job's pod of any namespace as `decidingNodeErr` counts one, at the pod's placement, at the launch's end and at each reading of the node during the run (`co_tenant`, with each such pod and its Job in `co_tenants`).
  After a refusal within the run's bound, the `-bound` from the run's first submission, of a Job it deleted, it submits the run's next attempt, a Job of its own, and goes on with it as with the first; a refusal past the bound, or of a Job whose delete failed, ends the run `refused`, as does the bound passing after a refusal with no attempt Ready, and a deciding run that ends so reports no result.
  Each attempt's admission record holds every refusal of the run up to it, each with the refused attempt's Job, the node, why, the node's machine family and type, when, the seconds lost from that attempt's submission and whether its Job was deleted (`refusals`, `$defs/node_refusal`), and the attempt's own Job, with when the launcher submitted it (`jobs[].submitted_at`); the record's `submitted_at`, its bound and `within_bound` count from the run's first submission.
  Each attempt keeps its own folder of the cluster folder, `cluster/jobs/<Job>/`, with its admission record, its readings of its node and the end of its watch, beside its own attempt folder of results by its pod's UID, and the driver of an attempt reads its own Job's folder alone (`JOB_NAME`), so a refused attempt's readings and partial output are never read as the run's.
  Only the last attempt's record can decide: the judge reads the newest attempt with the last attempt's saved Job record ("Running a run"), and `decidingNodeErr` still refuses that record where another build pod stood beside it between two of the launcher's readings.
  `envoy-job launch` prints each refusal as it comes, and fails where the run ends refused, naming each.

## Inputs no committed file names

This repository is public.
No committed file, run file or fixture names the build farm's bucket, its label domain, a host or a project id.
So `envoy-job render` takes two required inputs and refuses to render without either:

- `-bucket <bucket>`: the build farm's bucket for build Job inputs and results.
- `-label-domain <label-domain>`: the domain of the build farm's label and annotation keys.

The values live only in commands typed in a pod and in the issue tracker's records of a run.
The results folder (`-results-folder <folder>`) may carry an issue key, so committed examples use neutral placeholders.
The render's `-harness-commit <commit>` selects the harness's own build.
The effective run records both resolved values.

### Capture CLI and the initial spike Job

`loadgen envoy-capture scrub` works on a capture apart from any run.
It reads a raw capture directory and writes a **new** directory; it never edits the raw evidence.

```sh
go run ./loadtest envoy-capture scrub -in "$TMPDIR/raw/capture" \
  -out "$TMPDIR/scrubbed-capture" -rules "$TMPDIR/capture-rules.txt"
```

The rules file has one `<kind> <value>` per line.
Kinds are `host`, `bucket`, `domain` and `identity`; blank lines and `#` comments are ignored.
Declare every private host, bucket, label domain, registry/project/account name, owner and other private identity that the run used.
Keep this file outside the repository and outside staged build inputs.
Each distinct value gets one numbered placeholder everywhere, including paths; ids, counts, generations and timestamps not declared private remain unchanged.
The command removes credential headers, credential fields, URL user information and other credential forms listed in `capture_scrub.go`.
It refuses residual private values, unsafe names, links and JSON that the scrub would break.
It writes `scrub-manifest.json` with every output path, its hash and its substitution counts.

**Wire and binary evidence stays byte-exact.**
The scrub never rewrites `.wire` files, non-text files or compressed profiles.
It scans them, including decompressed gzip content, and refuses a file that would need a substitution.
This preserves NATS frame lengths and binary profile records.
The spike cluster uses only public fixture identities, so those captures need no private-name substitution.
The command's refusal is not a privacy pass; scan actual imported captures before committing them.

`spike.sh` stages and renders `spike/job.yaml.tmpl` for the initial capture spike (production runs render `job.yaml.tmpl` with `loadgen envoy-job render`):

```sh
bash loadtest/envoyload/spike.sh stage -out "$TMPDIR/spike-inputs.tgz" \
  -descriptor "$TMPDIR/capture-descriptor.json" -ci-tools "$TMPDIR/ci-tools.yaml"
# Upload this exact archive under in/<folder>/envoy-harness/; retain its generation and SHA-256.
bash loadtest/envoyload/spike.sh render \
  -image '<image>@sha256:<index digest>' -bucket '<bucket>' -label-domain '<domain>' \
  -results-folder '<folder>' -run '<run>' -session '<session>' -title '<title>' \
  -owner '<owner>' -project '<project>' \
  -input-object 'in/<folder>/envoy-harness/<run>/spike-inputs.tgz' \
  -input-generation '<generation>' -input-sha256 '<archive SHA-256>' -out "$TMPDIR/spike.yaml"
```

Every render input above is required.
`-mode capture` is the default; `-mode fail-shape` deliberately writes a failed result and exits nonzero for the manager's failed-Job fixture.
The stage command packs the current script bytes and module files, not a claim of a final own-head build.
It also accepts the optional system descriptor and a canonical tool-pin source; `spike/systems.py` documents the descriptor.
The descriptor's Prometheus entry names either the canonical `promtool` row or, for the spike alone, an archive identity (version, release URL and SHA-256) staged with the decision that accepted it.
The spike checks the downloaded archive's SHA-256 against that identity before it unpacks or runs anything, and records the identity's source in `prometheus/identity.json`; no harness code reads a staged spike identity.
A missing descriptor entry remains an explicit failure, while independent NATS captures still run.
No guessed baseline image tag is used.

The driver configures the three-server cluster, waits for its servers and raw subscriptions, and collects the raw files listed in `spike.sh`.
Each NATS container reads its own cgroup and process files through shared-volume requests.
The driver writes a stop marker on success or failure; each node stops its server and exits.
The bootstrap retains the verified source archive as `source-inputs.tgz`, writes `started.json` before builds and stores partial capture archives as the run proceeds.
The final `capture.tgz`, `manifest.jsonl`, `checks.jsonl`, `driver.log` and `spike-complete.json` or `spike-failed.json` are under the attempt's results prefix.
The end object lists missing shapes and the three critical stop categories: `cgroup-memory`, `copies` and `audit-readiness`.
A failed read, missing required shape or storage failure never yields a complete capture.

Submit only through the external build manager after a server dry run.
The submitter supplies manager active/ended records, observes pod state and logs while they exist, and records worker, machine type, create-to-Ready time and resolved image digests outside the pod.
Retrieve evidence from storage before deleting the Job.
The initial size annotations are placeholders, not measurements.
`/jsz` pagination is by account; the capture retains the requested consumer population without inventing consumer pages.
Prometheus supplies pending/firing alerts through `/api/v1/alerts` and the inactive rule through `/api/v1/rules`; both outputs are retained unchanged.

## Running a run

Run each command from `packages/envoy`.
The harness commit must be pushed, or held by a git bundle staged under `gs://<bucket>/in/<folder>/envoy-harness/`.

1. Render the run file into a Job:

   ```sh
   go run ./loadtest envoy-job render -run loadtest/envoyload/runs/<file>.yaml \
     -results-folder <folder> -bucket <bucket> -label-domain <label-domain> \
     -harness-commit <commit> -session "$OMP_SESSION_ID" -title '<session title>' \
     -owner <owner> -project <project> -image '<registry>/<worker>@sha256:<digest>' \
     -repo https://git.example/owner/legion.git \
     -out "$TMPDIR/<run>.yaml"
   ```

   The render prints the run id it gives this run, and refuses a run file that breaks a rule of "The run file".

   A run file with `driver: native` ("The native run files") renders its one pod ("Where a run runs") only from three more inputs, and the render refuses each one that is missing, naming its flag, and writes no Job:

   ```sh
     -profiles <measured profiles file> -benchmark-commit <commit> -worker <cluster> \
     [-nats-image '<registry>/nats@sha256:<digest>' -nats-version <version>] [-gate-only | -snapshot-build <phase>]
   ```

   `-profiles` is the measured profiles file, which the render stages whole into the run file with its name and SHA-256 (`measured_profiles`), so the record keeps the inputs the run read.
   `-benchmark-commit` is the commit whose `cmd/fanoutproto` the run builds; the run file writes `commit: benchmark` for it, and the render refuses any other commit there.
   `-worker` is the cluster the Job is pinned to, a run input since the build farm's buckets and machines differ by worker.
   `-nats-image` is the NATS image, by its digest, whose `usr/local/bin/nats-server` each NATS container runs, `testnats.HubImage` where unset; `-nats-version` is the version it runs, `2.15.4` where unset, and the cluster does not start when that binary reports another.
   `-gate-only` stages `native.gate_only`, which stops the run after the gate ("Where a run runs").
   `-snapshot-build <phase>` stages `native.snapshot_build`, which makes the run the build of that phase's snapshot ("Warm starts"), and is refused beside `-gate-only`.
   The render reads production's hub with the issue pod's own `kubectl` and its round trip of each route link from Cloud Monitoring as the pod's own account, and stages that reading as `native.route_round_trip`; it fails, writing no Job, where it cannot read either.
   A run that is neither a gate nor a build reads, from the run's bucket, the index of each warm phase's snapshot and stages it as `native.snapshots`, and the render refuses a warm phase whose snapshot no build has made, naming the `-snapshot-build` to render ("Warm starts").
   A committed run file that writes the profiles, the image, the version, `gate_only`, `route_round_trip`, `snapshots` or `snapshot_build` itself is refused.

   Before the manager dry run, follow the heavy-work procedure: read the live kind measurements and justify the run's resource requests and limits.
   Put any per-run resource changes in the rendered file, not in `job.yaml.tmpl`.
   Update that file's `size.<label-domain>/source` and per-container sizing JSON with the kind row read, any available earlier per-container measurements, and each allocation's justification.
   Keep this evidence with the run in the issue tracker, not in committed files.

2. Dry-run it on the manager, then create it:

   ```sh
   KUBECONFIG=<manager kubeconfig> kubectl -n builds create --dry-run=server -f "$TMPDIR/<run>.yaml"
   KUBECONFIG=<manager kubeconfig> kubectl -n builds create -f "$TMPDIR/<run>.yaml"
   ```

   The server dry run on the manager is the final word on the Job's fields.
   Submit a native run's Job with the launcher in place of the create, so that the record holds its admission and Ready times:

   ```sh
   go run ./loadtest envoy-job launch -manifest "$TMPDIR/<run>.yaml"
   ```

   It runs the issue pod's plain `kubectl`, with no `KUBECONFIG` of its own, which reads production's pods and their nodes in the cluster the pod runs in, and sends the Job's create and its Workload's reads to the manager and the reads of the admitted Job's pod and node to the worker that runs them.
   It writes `cluster/production.json` and each attempt's `cluster/jobs/<Job>/admission.json` under the run's folder with the identity of the metadata server, prints each refusal and the last attempt's Job's times, node, the other pods on it, zone, compute class, machine type and the node's creation time, how the launch ended and how many events it kept, and fails, naming the Job, where the last attempt was not admitted or not Ready within 30 minutes of the run's first submission, naming the Workload and Kueue's reason where Kueue evicted it, naming each read of the wait that failed, and naming each refusal where the run ends refused: a node that is not C4D, which it refuses as soon as the pod is placed there, and on a deciding run a node that holds another build pod, each refused by deleting the Job and followed by the run's next attempt within the bound ("The attempts of a run").
   It then reads the node's other pods every `-watch` until the Job ends and writes each reading, refusing a deciding run's node that takes another build pod and submitting the next attempt, and fails unless the last attempt's Job read complete before it was deleted ("The node and its neighbours"); stopping it early leaves the record of a deciding run without them, which the judge refuses.

3. Find the worker cluster that admitted the Job, as the heavy-work procedure's `job-where` step does.
   While the pod runs, watch its pods and follow the `driver` container's log there, and read the node's machine type.

4. Read the last attempt's Job's conditions on the manager until they read `Complete` or `Failed`.
   Delete the Job only once `envoy-job launch` has ended, since a Job deleted before its watch reads it complete leaves the watch's end `deleted`.
   Before deleting the Job, save its whole record:

   ```sh
   KUBECONFIG=<manager kubeconfig> kubectl -n builds get job/<name> -o json > "$TMPDIR/<run>-job.json"
   ```

5. Judge the run from storage:

   ```sh
   go run ./loadtest envoy-judge -check <check id> -bucket <bucket> -results-folder <folder> \
     -run <run id> -job-record "$TMPDIR/<run>-job.json"
   ```

   The judge reads storage with the issue pod's metadata credential, never from the worker after the Job ends.
   It refuses a Job record that is still active or that names another run, and a native run's record whose admission record is missing or shows its Job on a node that is not C4D ("The machine type").
   It prints a verdict for every clause of the check and exits 0 only when every required clause passes, or when the control's exact expected-failure set fails and every other clause passes.
   `-record <file>` judges a committed record in place of a run, a development aid: one record cannot show whether a later attempt of its run refused it ("The attempts of a run"), so its report says so (`note`, as text and in `-json`), no result cites it, and only the judgment of the run from storage is evidence; `-copy <kind>` judges a registered copy of a run's record.

6. Keep the saved Job record with the run's result, then delete the Job on the manager.

A check's result names the Job, the worker, the machine type, the build digests or commits, the harness commit, the profile version, the results path and the judge's output, with the head and the base commit.
The results path names the private bucket, so it goes in the issue tracker's record of the check, never in a pull request.
A pull request names each Job by its run id and the judge's verdict line.

## The run file

A run file is YAML under `runs/`, or under `runs/controls/` for a control.
Durations are Go durations (`90s`, `10m`).
The render refuses a run file that breaks a rule named below, before it writes a Job.
This excerpt of a move run leaves out Dispatch, which a run whose profile has a question-map rate also lists in `builds` and `programs`.

```yaml
checks: [h-v-event-faults]
driver: listener
executor: load
seed: 20261201
observers: [core]
harness:
  controls: []
builds:
  - program: listener
    commit: <commit>
programs:
  - program: listener
    machine_id: machine-0
    generations:
      - instance_id: machine-0-a
        address: 127.0.0.1:18080
        inbox_prefix: <prefix of machine-0-a>
        nats_user: <user of machine-0-a>
      - instance_id: machine-0-b
        address: 127.0.0.1:18081
        inbox_prefix: <prefix of machine-0-b>
        nats_user: <user of machine-0-b>
  - program: listener
    machine_id: machine-1
    generations:
      - instance_id: machine-1-a
        address: 127.0.0.1:18082
        inbox_prefix: <prefix of machine-1-a>
        nats_user: <user of machine-1-a>
session_assignment:
  - machine_id: machine-0
    share: 0.5
  - machine_id: machine-1
    share: 0.5
observer_server: nats-0
phases:
  - name: one-times
    profile: provisional-measure-2026-12-01
    scale: "1"
    ramp: 2m
    duration: 30m
    events:
      - event: rolling_restart
        at: 10m
        machine_id: machine-0
        new_instance_id: machine-0-b
        messages_after_move: 200
      - event: kill_delivering_replica
        at: 20m
        machine_id: machine-1
        messages_after_move: 200
settle:
  bound: 2m
expect_fail: []
```

### Top-level fields

| Field | Default | What it sets |
| --- | --- | --- |
| `checks` | required | The ids of the checks this run serves (`h-v-job`, …). The record keeps the list. |
| `variant` | `normal` | Every check has `normal` and `pre_counter_baseline` (a build before the delivery change, whose receipt and move comparisons are `not_available`); each requires the check's clauses that name no variant in `Only`. A check has another variant where a clause of its manifest in `clauses.go` names it in `Only`, and the table `variantKinds` there gives it its kind: a *case* variant requires only the clauses that name it, and an *addition* variant requires the normal clauses and its own. The case variants are `invalid_build` (the run names a build that cannot be fetched, and its check requires the stored failure, the build error and no offered load: `job.invalid-build`), `repair_window` (`h-v-counters`: `counters.repair-window`), `census_eligibility` (`h-v-recipients`: `recipients.eligibility`), `census_record_loss` (`recipients.record-loss` and `recipients.committed-uncounted`), `census_full_erasure` (`recipients.full-erasure`), `census_same_sequence` (`recipients.full-erasure` and `recipients.baseline-clock`), `gauge_two_process` (`h-v-traffic`: `traffic.binding-gauges`) and `gauge_binding_expiry` (`traffic.binding-freshness`). The one addition variant is `unrelayed_plant` (the never-relayed plant control of `h-v-events`: its normal clauses and `events.unrelayed-population`). A run of a variant of the table is refused, naming the check, where a check's manifest has no clause of that variant, since the judge could never pass it. Any other variant is refused with the table's variants listed. The judge reads each record alone: a check whose clauses are split across case runs passes only when the record of each of its run files passes its own variant's clauses. A variant is fixed in the run file, never chosen after a run. |
| `driver` | `listener` | The session driver: `listener` ("The session driver") or `native` ("The native driver"). Every other value is refused. |
| `executor` | `load` | `load` runs the phases below. `external_test` runs the `external_test` command instead ("External tests"). Another side may register an executor by name. |
| `external_test` | none | The command of an external test. Required with `executor: external_test`; a registered executor supplies its own descriptor through the same execution boundary. |
| `results_folder` | the render's `-results-folder` | The `<folder>` of the results path. The render's flag sets the effective value. |
| `harness.commit` | the render's `-harness-commit` | The commit of the harness's own programs: the driver, the evaluator and the rules. The render's flag sets the effective value. |
| `harness.controls` | `[]` | Patches under `controls/`, applied with `git apply` to the harness's checkout before its own programs are built. A control of the harness changes the harness, never a build under test. |
| `observers` | `[core]` | The observers the run starts, from a registry. `core` is side A's. Side B registers `counters`. `envoy-run -observers <list>` overrides the file's list, and the record keeps both. An unknown observer is refused, never left out. An observer registers its hooks on the running driver in its `Prepare` ("The observer driver handle"), and a run that selects an observer other than `core` makes the observer user and writes the record's fields only observers read: `offered_labels` in each phase and `served_series` of each listener build from a commit. Such a run also sets `ENVOY_OBSERVATION_ADDR=127.0.0.1:0` on each generation of the listener's observation build (`tags: [envoy_observation_test]`), and, where its checks hold `h-v-traffic`, declares an operation user for each generation of that build, which its entry of `programs` names (`operation_client`); a `gauge_binding_expiry` run whose observer interposes in its listeners' NATS path names each listener generation's interposed address (`interposed_nats_url`). A run of `core` alone does none of these. |
| `builds` | required | Each program under test ("Builds"). |
| `programs` | required for `load` | Each program the run starts and each of its process generations ("Programs and their identities"). |
| `session_assignment` | required for `load` | The share of the profile's simulated sessions that registers with each listener replica, by `machine_id`. The shares add up to 1, and each names a listener that is not an edge listener; otherwise a session has no replica, and the run is refused. A session's place among the shares is its number times the golden ratio's conjugate, modulo 1, so it keeps its listener at every scale, and each listener's share holds within a few sessions. Every session registers at its replica's own address, never through a balancer, so it moves only at an event that moves it. |
| `observer_server` | `nats-0` | The NATS server that the harness's stream reader, taps and observers connect to. An event that kills it is refused. |
| `seed` | required | The seed of every random choice of the schedule and of the sessions' answers. One profile version and one seed offer the same schedule. A run with no seed is refused. |
| `phases` | required for `load` | The phases, in order ("Phases"). |
| `dispatch` | `on` | `off` runs no Dispatch. It is refused while any phase's question-map rate is above 0. |
| `corpus` | none | The corpus a replay sends: `name` and `manifest_sha256`. The driver reads `gs://<bucket>/in/<folder>/envoy-harness/corpus/<name>/manifest.json`, refuses a manifest whose SHA-256 differs, and refuses each staged file that differs from the manifest. |
| `audit` | none | The audit connections of the API audit tally ("The API audit record"): `pending_limits` (`msgs` and `bytes` of each audit subscription) and `nojs` (`true` adds the account `NOJS` and its user `harness-nojs`). A run with `audit` is the audit run; a run without it has no subscriber to `$JS.EVENT.ADVISORY.API`. |
| `rule_overrides` | `[]` | Alert rules of the rules file replaced for this run: each entry names an `alert` and gives its `expr`, its `for`, or both. The record names each override. |
| `settle` | required for `load` | `bound`: the longest the run waits, after a phase or an event, for the work it waits on. |
| `knobs` | `{}` | Settings that exist for one control each ("Knobs"). |
| `nats` | `memory: 10Gi`; `memory: 32Gi` on a native run | `memory`: each NATS container's memory request and limit, a whole number of `Mi` or `Gi`, under which its server runs with the clustered hub's `GOMEMLIMIT` ("Where a run runs"). Below production's `10Gi` is refused. More is refused unless `sized_from` names the run whose cgroup peak it is sized from (`run`) and that peak in bytes (`cgroup_peak_bytes`, a NATS server's `peak_memory_bytes` in that run's record); `sized_from` beside `10Gi` is refused. A native run's is the deciding run's recorded `32Gi` alone, and anything else is refused ("A native run's limits"). No committed run file sets it. |
| `expect_fail` | `[]` | For a control: the exact clause ids that must fail, with each aggregate clause they fail. Every other clause of the check must pass. |
| `must_pass` | `false` | For a control that a correct harness passes: every clause of its check must pass. Refused beside a non-empty `expect_fail`. |

### Builds

Each entry of `builds` is one program under test.

| Field | Default | What it sets |
| --- | --- | --- |
| `program` | required | The program: `listener`, `dispatch` or `probe`, built from its main package under `cmd/` (`cmd/listener`, `cmd/dispatch`, `cmd/envoy-probe`); an image carries it as `usr/local/bin/envoy-<program>`. A native run's builds are `fanoutproto` (`cmd/fanoutproto`, from a commit) and `nats-server`, which only a digest names and whose image carries it as `usr/local/bin/nats-server` ("The native run files"). A build of any other program is refused (`BuildSpec.Validate`). |
| `commit` | one of `commit` and `digest` | A commit to build from: `bun run gen:go`, then `go build`. `head` is resolved by the render to `-harness-commit`. `baseline` is resolved by the render before submission, never by the worker: the commit `git merge-base origin/main <harness commit>` while that commit lacks `packages/envoy/cmd/listener/testdata/served-series.txt` (the delivery change adds it), else the first parent of the oldest first-parent commit of `origin/main` that holds that file. The record keeps the resolved commit. |
| `digest` | one of `commit` and `digest` | An image digest, fetched with `crane export`. |
| `settings` | `{}` | Environment settings of the program, by name. No secret goes here: the driver makes each secret a run needs and puts it only in its processes' environment. A probe build sets only the probe's timing, `ENVOY_PROBE_INTERVAL` and `ENVOY_PROBE_RECEIPT_BOUND`, each a positive duration: the driver sets each other setting of package probe (its `*Setting` constants), each of which names a resource of the run ("The probe"), and a probe build that sets one of them, or any other setting, is refused, naming it. A listener build that names `ENVOY_OBSERVATION_ADDR` is refused, naming it: the driver sets it ("The observer driver handle"). |
| `tags` | `[]` | Go build tags (`envoyharnessfault`, `envoy_observation_test`). The probe's `envoy_observation_test` build serves its control on `ENVOY_PROBE_CONTROL_ADDR`, which the driver sets for that build alone. The listener's serves its control on `ENVOY_OBSERVATION_ADDR`, which the driver sets to `127.0.0.1:0` on each generation of that build alone, and only in a run that selects an observer other than `core`; every other listener build refuses the setting at its start, and no listener inherits it from the harness's own environment. |
| `ldflags` | `[]` | Extra linker flags. |
| `flags` | `{}` | Test build flags by name (the delivery change's `maxWindowBuild`, `roleKeepWindowBuild` and `presenceIntervalBuild`; the traffic change's `censusPinnedTTLBuild`, `consumerMaxDeliverBuild`, `durableRetryDelayBuild`, `headWriteMaxDeliveriesBuild` and `floorPendingBoundBuild`), each passed as `-X` at its linker path in the code at the build's commit. |
| `controls` | `[]` | Patches under `controls/`, applied with `git apply` to the build's checkout before it is built. |
| `before_counters` | `false` | `true` marks a build before the delivery change (`main` at `9c715778` among them). |
| `relay_log_setting` | `ENVOY_RELAY_LOG` | The setting that turns on the delivery change's relay log records. The driver turns it on for every listener of a build with `before_counters: false`; no field turns it off. |

`tags`, `ldflags`, `flags` and `controls` need a build from a commit, and are refused beside a `digest`.

### Phases

| Field | Default | What it sets |
| --- | --- | --- |
| `name` | required | The phase's name in the record. |
| `profile` | required, and refused on a native run | A version of the profiles file. A native run names none: each of its phases reads the one version of the measured profiles file the render staged, and a file that holds another number of versions is refused. |
| `scale` | `"1"` | `"1"`, `"10"` (the ten-times rule), `fanout` or `topics` (the two stress profiles). Refused beside `steps`. |
| `steps` | none | The stepped schedule: the multiples of the one-times profile, one step each. R4's runs use `[1, 2, 4, 6, 8, 10]`. Refused on a native run, since a warm start restores one population before a phase's clock ("Warm starts"). |
| `step_duration` | required with `steps` | Each step's duration after its ramp. |
| `axes` | `{}` | A multiplier for each axis, by the axis's name; each other axis stays at its value. |
| `ramp` | `0s` | The time from the start of the phase's schedule to its steady window. A step first starts its sessions and binds its roles (`prepared_at` in the record), and its schedule's clock starts once they all have (`started_at`). |
| `duration` | required without `steps` | The steady window's length: offered load is measured from the ramp's end (`ramp_end_at`) to the end of the schedule (`ended_at`), before the settle. |
| `replay_rate_per_s` | none | Replays the run's corpus at this rate in place of the profile's webhook axis for the phase. |
| `events` | `[]` | Events of the catalogue, each `{event: <name>, at: <time from the phase's start>, <parameters>}`. An event the catalogues lack is refused. |
| `fault` | none | One planted fault of the catalogue, `{fault: <name>, <parameters>}`, over the phase's first step. A fault with no maker is refused. The driver arms it once the step's sessions have started and its roles are bound, before the schedule's clock starts; keeps it in effect through the ramp, the measured window and the settle; and removes it only after the comparison cut of the transcripts. The fault's record holds those times in `boundaries`: `armed_at`, `measured_from` (the ramp's end), `workload_stopped_at` (the schedule's end), `settled_at`, `comparison_cut_at` and `removed_at`. The stored messages, the transcripts and the raw `/metrics` snapshots it compares are all of that one window. |
| `decision_trace` | `on` on a native run; refused on a run on the listener | Whether fanoutproto's decision trace, its "fan-out decided a source" line of each source an owner decides, is on in the phase: `on` or `off`, and any other value is refused. Each replica starts with the first phase's state, and the driver switches every running replica to each later phase's state at its start ("The native driver"). |

A load run's deadline holds, beside its 30-minute build allowance (`DefaultLoadBuildAllowance`), its phases and its settle bound, the time its session driver takes before each step's clock (`startAllowance`): the sessions the driver starts or registers again for the step, at the driver's stated rate, rounded up to the second, and the longest the driver then waits before the clock.
A native run's deadline holds its own time before each step's clock instead ("The native run files").
The listener's driver starts only the sessions a step adds to the step before, since the schedule numbers a step's sessions from 0 and the step carries the rest, and it waits for nothing.
Its rate is 20 sessions a second (`listenerStartsPerSecond`): half the 39 a second of run `h-v-job-9c715778-261210-130254-c615`, whose one-times step started 2,169 sessions and bound 2,008 roles in 55.2 seconds, from `prepared_at` to `started_at`, so a busier cluster still fits.

### Knobs

Most knobs plant a control; `drop_concurrency` sets the stop measure and `session_plugins` states a run's offered plugin versions.
The run file names each knob and the record keeps it.

| Knob | Value | What it does | Control |
| --- | --- | --- | --- |
| `reads_skew` | duration | Delays the start of one server's step reads. | `runs/controls/h-v-memory-skew.yaml` (`6s`) |
| `reads_response_delay` | duration | Delays one required read's response, or a later `/jsz` page. | `runs/controls/memory-late-response.yaml` (`6s`) |
| `audit_pending_limit` | messages | Sets each audit subscription's pending message limit, low enough that the client drops advisories. | `runs/controls/audit-pending-limit.yaml` |
| `audit_skip_readiness` | `true` | Makes the first `/varz` read before `/subsz` lists every audit connection. | `runs/controls/audit-skip-readiness.yaml` |
| `foreign_secret` | count | Signs that many replayed deliveries with a secret other than the run's. | `runs/h-v-replay.yaml` (`1`) |
| `handback_proxy` | `stalling` or `reading` | The proxy of `takeover_stalled_handback`. `stalling`, the default, stops reading the client's socket; `reading` reads the bytes and holds them. | `runs/controls/h-v-drive-events-reading-proxy.yaml` |
| `drop_concurrency` | an integer from 1 to 64 | Sets how many of the sessions a step drops stop at once ("The session driver"). The default is the run's session concurrency: 4 on the listener (`workloadSessionConcurrency`), 32 on a native run (`nativeStartConcurrency`). | none: the stop measure on the one-times cluster runs it at `4` and at `32` |
| `session_plugins` | a non-empty ordered list of distinct `{plugin, plugin_version}` string pairs | Schedule session `n` registers with entry `n mod len`; carried and churned sessions retain that assignment. Without the knob, both fields are empty. | none: the traffic run offers three versions |

### External tests

`executor: external_test` runs one command in the Job in place of the phases, with the same builds, storage, private Postgres and process-output capture as a load run.

```yaml
executor: external_test
external_test:
  source_commit: head
  argv: [bash, -c, 'go test -count=1 -json -run "^TestTheCountAtSendFaultHasIndependentEvidence$" ./loadtest/envoyload > "$RUN/go-test.json"']
  env:
    RUN: $RUN
  max_duration: 40m
  expected_artifacts: [go-test.json]
  mode: normal
```

The command runs in `packages/envoy` of the checkout at `source_commit` (`sourceDir` in `run.go`, the `Dir` of `RunExternalTest`'s command), so `./loadtest/envoyload` names the package.
The driver expands no `argv`, so the example's `bash` writes `go test -json`'s output, one JSON event a line, to `$RUN/go-test.json` through `RUN`, which `env` sets.

| Field | What it sets |
| --- | --- |
| `source_commit` | The commit whose checkout the command runs in, from `packages/envoy`. `head` is the render's `-harness-commit`. |
| `argv` | The command and its arguments. |
| `env` | The command's environment. A value may name `$RUN`, the attempt's working directory, and `$LEGION_TEST_PG_DSN`, the connection string of the Job's own Postgres, which the Job sets inside the pod. The driver expands those two names and no other, and the record keeps each value as written, never the expanded string. |
| `max_duration` | The bound of the build, the setup and the command together. The render adds the 300-second deadline reserve, which includes the 120-second finalization bound. |
| `expected_artifacts` | The files under `$RUN` that the command must write. Each is stored and cited by its object, size, SHA-256 and generation. |
| `mode` | `normal`, `capture`, `native_control` or `input_copy`, recorded so that a real failing exit of a control is kept and matched, never relabelled a success. |

The record keeps the child's actual exit code or signal and every artifact.
A missing artifact, a failing child or a failed finalizer never reads as a success, and a successful exit with no artifact is not one.
The attempt's `status` says whether the attempt finished and stored its evidence; it is not the test's verdict.
`execution` in the record holds the executor; for an external test also the `external_test` descriptor (with `max_duration_s`), the child's `instance_id`, whose output is in `process_output`, its `exit` (code, signal, `timed_out` and times), each stored artifact, each path in `missing_artifacts`, each binary's SHA-256 under `binaries`, and `extension`, an object of the side that registered the executor.
The descriptor is recorded before observer preparation, builds and setup, so an early failure retains the command and environment as written.
If setup or the build fails before the external command starts, `instance_id` and `exit` are `null`; the record never invents a command start or exit.
Observer preparation, target builds, private Postgres setup and the command share the attempt's work deadline.
That deadline is 300 seconds before the pod's deadline.
No preparation step starts after it, and cooperative work already running receives cancellation then.
Preparation interrupted by that deadline writes `cut_short` with its failures and `load_offered: false`.
Finalization stops every child the setup started.
Caller cancellation or a preparation failure before the work deadline writes `failed`.
Another side may register an executor that calls the same primitive: side B registers `api_accounting` for its API proof, documented in `COUNTERS.md`.

### The native run files

A run file with `driver: native` runs fan-out's benchmark prototype, `cmd/fanoutproto`, on the native path ("The native driver"), and holds the arm under test in `native`:

```yaml
checks: [fanout-v-bench-run]
driver: native
executor: load
seed: 20903
native:
  layout: scan
  partitions: 4
  stopped_replicas: 1
  deciding: true
builds:
  - program: fanoutproto
    commit: benchmark
    settings:
      ENVOY_FANOUT_BATCH: "256"
  - program: nats-server
programs:
  - program: fanoutproto
phases:
  - name: one-times
    scale: "1"
    ramp: 2m
    duration: 15m
settle:
  bound: 2m
```

`native.layout` is `scan`, the partition-scanning arm, or `router`, the read-once arm; `native.partitions` is at least 1; `native.stopped_replicas` is how many of fan-out's replicas the driver stops once all are ready, before the first phase, and must leave one serving.
`native.deciding: true` marks a run of the deciding benchmark: its pod shares its node with no other build pod ("Where a run runs"), the launcher refuses a node where another build pod stands and runs the next attempt ("The attempts of a run"), and the judge refuses its record where the launcher's readings show another build pod on the node ("The node and its neighbours"); a smoke's own file leaves it out.
The number of replicas, the context cap and the byte limit of each stream fan-out writes are `native_inputs` of the measured version, not fields of the run file ("The profiles file").
`commit: benchmark` and the `nats-server` build's digest and version are the render's inputs ("Running a run").

A native run starts no listener, role service or Dispatch, so it refuses `session_assignment`, `dispatch: on`, every observer but `core`, `steps`, a phase multiplier on an axis it does not offer, a build or program of the listener, Dispatch or the probe, and a `fanoutproto` setting the driver sets (`fanoutDriverSettings` in `run_native.go`), naming each.
Its events are `kill_delivering_replica`, `kill_nats_server`, `reconnect_all`, `fill_mailboxes` and `raise_partition`, and its one planted fault is `paused_former_holder` ("The native driver", "The full-store phase", and `raise_partition` below).
`kill_delivering_replica` takes no `machine_id`: its `owner` is `partitions` (the default) or, on the read-once arm alone, `router`.

The files under `runs/native/<layout>/` are the output of one generator, `nativeRunFiles` in `runs_native_test.go`; `TestTheNativeRunFilesRenderIntoTheirArmsAndFaults` renders a selection of them with synthetic measured inputs and checks the run each becomes: its arm, partition count, seed, stopped replicas, benchmark commit, scales, events, fault and decision trace, that the full-store phase is in each `load-p<n>-s20903.yaml` after its ten-times phase, last in each short file and in no other file, that each `load-p<n>-s20903-repeat.yaml` is its `load-p<n>-s20903.yaml` without that phase, and that `raise_partition` is in each margin file and in no other.
For each layout and each engineering seed (20903, 20904 and 20905), `nativeRunFiles` writes `load-p<n>-s<seed>.yaml` at every partition count from 1 to 32, with a one-times and a ten-times phase of 15 minutes each, and in seed 20903's the full-store phase after them ("The full-store phase").
Beside each `load-p<n>-s20903.yaml` it writes its repeat file, `load-p<n>-s20903-repeat.yaml`: the same file without the full-store phase, which the second run of that load reads.
This benchmark line carries only these native runs: it omits INFRA-8500's listener and the runs on the listener that it drives.
At each bracket count (1, 2, 4, 8, 16 and 32), the generator writes one file for each stress profile and fault: `broad-follow`, `reconnect-all`, `kill-delivering-replica`, `kill-nats-server` and `paused-former-holder`, plus `kill-router-owner` on the read-once arm.
At each bracket count it also writes, for seed 20903 alone, the margin file `margin-p<n>-s20903.yaml` of R2's margin: one phase, `margin`, at scale `"10"` with `ramp: 2m` and no `duration`, whose one event is `raise_partition` at its start with `rung: 3m`, `window: 2m`, `ceiling: 29` and `drain_bound: 10m`, and no fault.
Each `kill-delivering-replica` and `kill-router-owner` file runs its kill phase at scale `"10"`, since R2 and R5 time a takeover at ten times.
For each layout it also writes the short file `short-p2-s20903.yaml`, which one short Job of each arm runs before the deciding runs to rehearse the deciding mark, the launcher's refusals ("The attempts of a run") and the full-store phase: a deciding run at 2 partitions of seed 20903, a one-times phase of 5 minutes, its decision trace off, and then the full-store phase ("The full-store phase"), which turns the trace on at its start.
The generator writes `decision_trace: off` on every phase but the full-store phase, which it writes `on`, because the load, stress profile and fault phases are compared across the two arms and the trace's cost falls unequally on them; a run file that leaves the field out, as a smoke run's own file does, traces every phase.
It writes `native.deciding: true` in every file, each being a run of the deciding benchmark, and `TestTheNativeRunFilesRenderIntoTheirArmsAndFaults` holds every committed file to the generator's.
It sets `ENVOY_FANOUT_BATCH: "256"` on the `fanoutproto` build of every file, the Batch the measured version records, rather than leaving the run to `scan.DefaultBatch`, so a change of that default changes no deciding run; the run's record keeps the build's settings, and the full-store phase takes its Batch from them (`fanoutBatch`).
Run every file twice, as separate Jobs with the same seed, for one complete repeat of the paired matrix, with three exceptions.
Each `load-p<n>-s20903.yaml` runs once, and its repeat file once in place of its second run, since R2 runs the full-store phase once for each arm and count, in the first load-profile run of seed 20903, and the other load-profile runs hold none; the second run of every other load file is the same file again, so no other repeat file exists.
Each margin file runs once: one margin run for each arm and passing count, of seed 20903 alone.
Each short file runs once, before the deciding runs.
Every load file, every short file, every stress profile file and every margin file stops one replica, so that with the measured two replicas one serves alone, owning every partition, and the run measures it against its container's limits ("A native run's limits").
A file that kills or pauses a replica (`kill-delivering-replica`, `paused-former-holder` and `kill-router-owner`) stops none: with one of two stopped, the kill would leave no replica to deliver next and the pause none to take the paused one's partitions over, so the fault starts with both serving and the survivor serves alone after it.
The load at every count from 1 to 32 has its own file; a stress profile or fault at a count outside the bracket, below the first passing count, runs from the bracket file of the same kind with only `native.partitions` changed, and the evidence records the rendered file; so does the margin run at a passing count outside the bracket, from a bracket count's margin file.
A load above 32, each extension step of the selection ("The fan-out table") and every integer between its last failing step and its first passing one, renders from the same seed's `load-p32` file with only `native.partitions` changed, and the evidence keeps the rendered file: `envoy-job render -run <path>` embeds the run file whole, so such a count needs no new commit, and `nativeRunFiles` writes the counts 1 to 32 alone.
Write them again after a change to the generator:

```sh
go test -run '^TestWriteNativeRunFiles$' ./loadtest/envoyload -args -write-native-runs
```

A native run's deadline holds, before each phase's clock, the time its driver takes there (`nativeDuration`).
A warm phase ("Warm starts") holds its snapshot's restore and fan-out's start (`nativeRestoreAllowance`): its archives' bytes at `nativeRestoreBytesPerSecond`, its live sessions' live subjects opened at 40 a second (`nativeStartsPerSecond`), each rounded up to the second, and `nativeWarmStartBound`, 10 minutes.
Any other phase holds its starts and catch-up: the native driver starts or registers again every session of the step, its scheduled and its absent ones, since a carried session's contexts follow the step's plan, at 40 a second, the 41 a second that four at a time reached on the deciding run's cluster, which 32 at a time can only pass, and it then waits at most `catchUpBound`, 15 minutes, before the clock.
So a fanout or ten-times step, 21,690 scheduled and 79,390 absent sessions of the measured version, holds 543 seconds for its live subjects beside its restore and 10 minutes where it starts warm, and would hold 2,527 seconds and 15 minutes where it started cold.
A snapshot's build holds, beside its 30-minute build allowance, no phase and no settle: its phase's starts at 40 a second, then its registration sources at `nativeBuildSourcesPerSecond` and `snapshotBuildTail`, 30 minutes (`nativeBuildAllowance`).
`runs/native/controls/` holds the native controls, which no generator writes and the render takes as any native run file: `warm-start-p1-s20903.yaml` runs the measured fanout step alone, on one partition of the scan arm, with a ramp of 1 minute and a duration of 3, starting warm from its snapshot, so its record shows the restore, the clean start and the phase (`phases[].warm_start`), and `warm-start-router-p1-s20903.yaml` runs the same on the read-once arm.
Each file rendered with `-snapshot-build warm-start` is the build of its snapshot, whose record shows the starts' rate and fan-out's catch-up (`cluster.snapshot_build`); `TestTheWarmStartControlRestoresItsFanoutStepInItsDeadline` holds the deadline of each run and each build.

`raise_partition` (`native_margin.go`) runs R2's margin ladder as one unbroken climb: the margin phase is one step, and the load neither stops nor settles between rungs, each rung a span of `rung` measured over its last `window`, so that its first part lets the raised rate settle.
Rung 0 starts at the phase's ramp's end and is the ten-times load alone; at its end the event sets o once, the offered per-partition rate, in copies a second as the copies the publication log, the harness's own record of what it stored, offered every partition in the window, by the contexts `nativeLedger` gives each source, divided by the count, and in bytes a second as that rate times rung 0's mean stored copy size, since a copy's stored size is fan-out's rebuild, not the driver's.
Each later rung k adds, beside the load, sources whose every eligible recipient is a session of partition 0, drawn by the full-store burst's source maker with a partition filter (`sourceMaker.routes`), at the rate that brings partition 0's offered copies from its own rung-0 rate to o × 1.25^k a second; a publisher of the ladder's own adds them, from the moment the rung before is measured, early in the rung's unmeasured first part.
So that they keep the profile's family mix and recipient-count histogram, the margin step's plan gives each routed message of the schedule with r recipients an audience of partition 0's contexts alone as well (`planNative`, `nativePlan.raised`): a topic or GitHub audience of r of partition 0's contexts, its GitHub repository among the workload project's, and direct mail or a sender notice to a session of partition 0 holding r; the ladder takes these in schedule order, as often as the schedule draws each.
A draw of more recipients than partition 0 holds, its contexts for a topic or GitHub audience and its largest session's for direct mail, is capped at that many, and each rung records how many of its sources were (`capped_sources`).
Partition 0 is the one raised because it carries the authority writer and the control fence besides its copies.
The event applies no mark: the ladder ends after the first rung whose window shows partition 0 storing fewer than 90% of the copies the publication log offered it there (`behind`), else after one whose added sources' open loop was at its bound in its window and that offered partition 0 under 95% of its intended rate there (`driver_limited`, "Offered load"), since a later rung cannot offer more, else after rung `ceiling`, 29 at the most, about 646 times o (`ceiling`); its stop ends the step's schedule.
A window's stored copies are every copy partition 0 stored in it, whatever source each copies, so a backlog one rung leaves counts in the rung whose window stores it.
A rung's window closes on each stream its count reads, ENVOY_NOTIFICATIONS for the offered copies and ENVOY_MAILBOXES for the stored ones, only once that stream shows a message stored after the window's end: a JetStream leader stamps each message as it takes it and stores messages in sequence order, so a message stamped just before the end can become readable only after it, and once a message stored after the end is readable every message stored before the end is too.
The ladder reads each stream's last stored time at its leader every 100 ms (`closeWindow`), both streams together at most for the next rung's first part, `rung` − `window`, which that rung's window leaves out; a stream that showed no message stored after the end by then closes the window quiet, its count reading up to its last sequence at its leader then, and the rung names it (`closed_quiet`).
Only then does it read the window's offered and stored copies, so the next rung's raise waits at most that bound after the window's end.
After the last rung the step settles as the full-store phase does: it reads ENVOY_NOTIFICATIONS' last source and the committed checkpoints every half second until partition 0's passes it or `drain_bound` has passed, and settles until the later of that and `settle.bound` after the step's end; a delivery with no frame then whose source is above its partition's checkpoint, or the router's, counts as owed (`FullStoreDrain.owes`).
The correctness counts are read once, after that drain, for the whole ladder, as the step's own counts over every source from rung 0's start: any lost, owed or twice-delivered delivery fails the whole ladder, which the record says, and no margin is read from it.
Each rung's other steady measures are read for its window after the drain: the copy lag and receipt latency of the sources stored in it, its `hot_recipient` ("The stored kinds"), each replica's and each NATS server's container window, whose peak memory is each server's `memory.current` sampled in the window, the JetStream API requests the replicas' proxies read in it, and its sender latency, `publish`, the answer times of the harness's publishes answered in it, drained with the step's own answers; fan-out's streams, `fanout_streams`, its durable objects, are read as its window ends, each as its leader answers `STREAM.INFO`. The step's own measures are the whole climb's.
A margin phase takes `steps`, `step_duration` and `duration` from no run file: its one step lasts its ramp and `ceiling` + 1 rungs at the most, its length adds the drain bound, and the run's duration holds the step's one read of the stored kinds.
A run file that names `raise_partition` on a run on the listener, with a `rung`, `window` or `drain_bound` that is no positive duration, a `window` longer than its `rung`, a `ceiling` past 29, at a time other than `0s`, or beside another event or a fault in its phase, is refused.
The record's `margin` gives the phase, partition 0, the count, the step 1.25, the ceiling, the rung, window and drain bound in seconds, o in copies and bytes a second with rung 0's mean stored copy size, and for each rung its index, its window, its intended rate for partition 0, the copies and copy bytes a second the publication log offered partition 0 there and the copies and stored copy bytes a second it stored, the same over every partition undivided, the streams whose window closed quiet, the sources it added and how many were capped, how long its added sources' open loop was at its bound in the window, whether it was driver-limited and behind, and its window's steady measures; then the ladder's `stop`, the drain's last source and checkpoints, whether partition 0's passed it, how many sources it had not, the whole ladder's `correctness`, and its added sources' `offered_load` ("Offered load").

## Programs and their identities

Each entry of `programs` is one program the run starts.

| Field | What it sets |
| --- | --- |
| `program` | `listener`, `dispatch` or `probe`, the programs the driver starts; the build of the same name runs it. Any other program is refused, naming the three. |
| `mode` | The program's mode where it has more than one (Dispatch's `server`). The probe takes none. |
| `machine_id` | A listener's machine id, `ENVOY_MACHINE_ID`. Dispatch and the probe take none. |
| `edge` | `true` for the edge listener, which runs with `ENVOY_EDGE_PROJECTS=LOAD`, the project the broker stand-in answers repository `example/load` for. It takes the refusal workload alone; no consumer-delivery session registers with it. |
| `generations` | Each process generation: `instance_id`, `address`, `inbox_prefix` and `nats_user`. The first generation starts at the run's start; a later one starts only through the event that names its `instance_id` (`rolling_restart`), or, for the probe, through its control (`ProbeControl.StartNext`). |

Every measured process generation has identities of its own, set before its first request:

- **`instance_id`**, unique in the run and free of whitespace; a listener takes it as `ENVOY_INSTANCE_ID` and names its main bus connection `envoy-listener <ENVOY_INSTANCE_ID>`, before the build and privacy suffix that `internal/bus` adds.
  A duplicate is refused.
- **`address`**, a loopback address of its own.
- **`inbox_prefix`**, used by every one of its connections: `ENVOY_INBOX_PREFIX` for a listener and `DISPATCH_NATS_INBOX_PREFIX` for Dispatch.
  An edge generation gets a fresh machine id and the grant-compatible inbox prefix family of the edge, and the record keeps the prefix it actually used.
- **`nats_user`**, a NATS user of its own with its program's grants (the `natsgrant` sets `Listener`, `Edge`, `Dispatch` and `Session`).
  A measured generation without a user of its own is refused.

The harness's own observers have users and inbox prefixes of their own, apart from every measured program.
In a run that selects an observer other than `core`, the observer connection connects as `harness-observer` with the inbox prefix `_OBSERVER`, inside which no generation's `inbox_prefix` may lie ("The observer driver handle").
In such a run whose checks hold `h-v-traffic` and whose listener build is the observation build, each listener generation also has an operation user, `<nats_user>-operation`, with the generation's own grant and the inbox prefix `_OPERATION.<instance_id>`, for the second client the generation's observation control opens (`DriverView.OperationClient`); no generation's `inbox_prefix` may lie inside `_OPERATION`, in any run.
That user's connection and requests are the generation's: the observer user subscribes its inbox, the generation's row names it, and the audit tally files its advisories under the generation's connection name ("The API audit record").
The record's program map (`programs` in `results.json`) gives each generation's identities, its account, whether it is measured, its build, its process id, its start and end, the connection names the servers saw from it (`/connz` and the servers' logs), and, where side B reads it, the relay log's process id.
A listener generation's row also names its operation user and that user's inbox prefix, where it has one (`operation_client`: `nats_user` and `inbox_prefix`), and, in a `gauge_binding_expiry` run whose observer interposed in its NATS path, the NATS URL it started with, its user and password left out (`interposed_nats_url`).
The observer connection, once an observer opens it, has a row of its own: program `observer`, not measured, no build, its user, inbox prefix and connection name, the harness's process id, and when it opened and closed.
A connection that no row of the map owns makes every comparison that needs it incomplete; no harness identity absorbs an unknown connection.
A mode the run does not start is listed in `programs_not_run` with its reason, never recorded as a measured zero: Dispatch's `redeliver-webhooks` mode needs a stand-in for GitHub's hook-deliveries API, which no run of this harness starts.

### The probe

A `programs` entry `program: probe` starts the probe (`cmd/envoy-probe`, whose README has its settings, its lines and its observation build), built by the `builds` entry of the same name.
A run starts one probe at most, beside a listener that is not the edge's; a run with a probe and no such listener is refused, naming it.
A probe generation's `address` is where its `/metrics` answers: the probe's `ENVOY_PROBE_METRICS_ADDR`, the rule evaluator's `probe` scrape target and its readiness URL.
From the generation's `instance_id` the run makes its sessions, `probe-<instance_id>`, which holds the role and receives every probe message, and `probe-<instance_id>-sender`, which sends them; an `instance_id` that cannot name a session, one with a `.`, is refused.
Every generation claims the role `LOAD.probe`, the workload project's role `probe`, so the claim passes from one generation to the next, as a session's role passes when its process is replaced.
The generation's `nats_user` holds its holder session's grant (`natsgrant.Session`): the probe's connection subscribes that session's relay subject and answers its frames there, under the name `envoy-probe`; its sender makes HTTP calls alone.

The driver sets each setting that names a resource of the run on each generation, over the harness's own environment less each of package probe's own settings (its `*Setting` constants):

| Setting | Value |
| --- | --- |
| `ENVOY_PROBE_LISTENER_URL` | `http://` and the address of the first live listener replica that is not the edge's: at the run's start, the first such listener's first generation. |
| `NATS_URLS` | The run's servers, with the generation's `nats_user` and its password. |
| `ENVOY_PROBE_METRICS_ADDR` | The generation's `address`. |
| `ENVOY_PROBE_TOKEN_FILE` | `<work dir>/probe-bearer`, mode 0600, holding the bearer the run's listeners admit (their `ENVOY_API_TOKEN`), which both sessions present. |
| `ENVOY_PROBE_SESSION_ID`, `ENVOY_PROBE_SENDER_ID`, `ENVOY_PROBE_ROLE` | The sessions and the role above. |
| `ENVOY_PROBE_CONTROL_ADDR` | `127.0.0.1:0`, for a build with the tag `envoy_observation_test` alone: the probe binds a free loopback port and names it in its `listening` line, which the driver reads from the generation's output once it is ready, refusing a start whose output names none, and records as the generation's control address. Every other build refuses the setting at its start, so it is unset there. |

The build's `settings`, the probe's timing alone, come after them, and `HOME` is a directory of the generation's own under the work directory, as for every program; no setting of a listener or of Dispatch reaches the probe.

The probe's first generation starts after the setup hooks and the route probe, which asks the probe nothing, and before the rule evaluator, which reads its `/metrics` at its start ("Setup hooks").
It is ready once `GET /metrics` answers 200, since it serves no `/readyz`; a generation whose process ends before then fails the run, naming it.
Each generation's output is spooled and its resources sampled as every program's, its entry of `programs` holds its sessions, role and control address beside its identities, its start is a `process_start` line, and a kill through its control a `process_end` line ("Event parts").
The generation that runs at the run's end gets `SIGTERM` with Dispatch and the edge listeners, and the driver awaits its Wait result and both EOFs.

A maker or a hook controls the probe through `EventContext.Probe` (`ProbeControl` in `workload.go`), nil where the run names no probe: `Current` and `Generations` give each generation's instance id, addresses, sessions, role, output spool (`ProcessSpool`, which `Snapshot` reads while it runs), start and end.
`Kill` sends the running generation `SIGKILL`, as the listener kill does, after a process sample, and awaits its Wait result and both EOFs, which its entry's `ended_at` and a `process_end` line record.
`StartNext` starts the run file's next generation, with its own address, user and inbox prefix, and waits until it is ready, as the run starts the first; a generation that ended never starts again.
`StartNext` refuses while a generation runs, and where the run file names no generation the run has not started, naming why.

### Accounts

`nats/values.yaml` renders an `accounts` block in every run:

| Account | JetStream | Users |
| --- | --- | --- |
| `ENVOY` | yes | every measured program's users, the simulated sessions' users and the harness's own users; the harness's own user may read the `envoy_census` bucket; in a run with an observer other than `core`, `harness-observer` subscribes the JetStream API, the acknowledgements, the consumer advisories, each generation's inbox, an operation user's among them, and its own, and publishes JetStream API reads alone; in such a run whose checks hold `h-v-traffic` and whose listener build is the observation build, each listener generation's operation user holds that generation's grant and subscribes its own inbox too |
| `AUDIT` | no | `harness-audit`; it imports `$JS.EVENT.ADVISORY.API` from every other account, each under a subject prefix of that account's name |
| `SYS` | no; the `system_account` | `harness-sys`, for `$SYS.REQ.SERVER.<id>.VARZ` |
| `NOJS` | no | `harness-nojs`; only in a run with `audit.nojs: true` |

Each account but `AUDIT` exports `$JS.EVENT.ADVISORY.API` to `AUDIT`.

## The NATS cluster and its values file

`packages/envoy` holds one NATS chart archive, `infra/internal/natschart/nats-2.15.1.tgz`, which the infra code embeds and tests.
`nats/render.sh` checks that archive's SHA-256, runs `helm template` with `nats/values.yaml` (three servers, JetStream with three replicas of each stream, `prof_port`, the monitor port, `max_payload`, the account consumer limit, and the accounts above), and the chart's `nats.conf` is committed as `nats/nats.conf.tmpl`.
Each `loadgen envoy-node` fills its server's name, loopback ports, routes and store directory into that template, and supervises its server: it kills, stops, continues, starts and reloads it, and reads R4's container files, its container's `memory.max` and `memory.events`, and the `GOMEMLIMIT` of its server's `/proc/<pid>/environ`.

Other work that changes the cluster (a NATS exporter, a file store, more accounts) changes `nats/values.yaml`, runs `nats/render.sh` and commits the new `nats/nats.conf.tmpl`.
A row of `loadtest/cluster/cluster.test.sh` part `units` holds the committed render equal to a fresh one.

## The session driver

`Sessions` (`sessions.go`) is the one interface through which the workload and the events reach sessions.
It starts and stops a session, follows topics, sends a direct, role or topic message, and sets each session's answer policy: `received`, `progress`, `done`, `nak`, slow (one receipt each 10 seconds), absent or silent.

Each session writes a transcript: each frame with its stored sequence, its time, its `Envoy-Delivered`, `Envoy-Gap` and `Envoy-Stored-At` headers and its reply subject; each registration answer with the listener that gave it and its `gap`; and each reply it sent.
A gap notice counts once as the client reads it: an answer's gap and the next frame's gap for the same resume point are one notice.

`sessions_listener.go` is the listener's implementation, on `loadtest/listenerclient`: each simulated session has its own NATS connection and its assigned listener, and answers each word at the shares the run's seed draws.
`sessions_native.go` is the native path's ("The native driver").
Each session has a client instance id, minted at its start (its first delivery epoch) and kept by a move.
Its registrations and its role claims (`POST /v1/roles/set`) name it.

A session ends as production's stop does.
It hands back each role it holds, as an unsubscribe of that role's one topic (`POST /v1/interests/unsubscribe`).
It then deletes its session (`DELETE /v1/sessions/<id>?client_instance_id=<instance>`) and closes its connection.
Each call names its client instance.
The listener deletes only a session its own cache holds, and only where the recorded instance is the one the delete names.
A step's drops, the profile's churn, `clean_stop` and `new_delivery_epoch` are stops.
A planted kill, a silenced session and the run's end are not.
An unsubscribe of all of a session's topics never stands for a session end.
The one the harness sends is the interest removal of the drive `interest_registration`, a case of its own.
A hand-back or a delete the listener refuses, or that gets no answer, fails the stop; the connection still closes.
A session that churn starts again under its id claims again each role it held, as a resumed client claims its own.

Each phase's record gives each stop of its step under `session_stops`.
These are the stops of the step's drops, before its window, then those of its churn and its events.
Each stop has its `session_id`, `listener_instance`, `client_instance_id` and `started_at`.
Each role hand-back has its `role`, `status`, `answered_at`, `took_ms` and `error`, and so has the stop's `delete`.
A `status` of 0 is a call that got no answer.
A stop's `deleted` is the listener's delete outcome: `true` means the registration is absent after the delete, `false` means it was kept, and `null` or an absent field means unknown.
An idempotent successful delete of an already-absent session is not another session end.

At the step's end, its entry in `phases` stores the whole `registration_transcripts` and `recipient_transcripts` once.
These are the registration answers and frames of every session in that step's record period, including sessions no event touches.
Each registration transcript also holds what its request named: `RequestRecorded`, `SentAt`, `Plugin`, `PluginVersion`, `ClientInstanceID` and `ResumePresent`; a transcript with no `RequestRecorded` comes from a record written before they were kept.
A session's own keep-alive registration also holds `KeepAlive: true` and `KeepAliveLagMS`, how many milliseconds after the keep-alive came due its request was sent, a registration pause it waited out included; a registration of any other kind holds neither.
The period begins before the step's preparation and ends at its end snapshot, after the settle when the step completes; it includes no records from the previous step.
Registration and session-lifecycle comparisons read the whole-run ledger below, so registrations between a phase's snapshot and the next period's reset remain included.
Delivery comparisons read the phase transcripts, never an event's session-scoped copy.
Transcript members keep the Go types' serialized names, such as `SessionID`, `ListenerInstance`, `At` and `ReceivedAt`.
A transcript slice with no records can be `null`, and a registration's `Topics` can be `null`.

Sessions carry across the steps and phases of a run.
A step starts the sessions its schedule adds and stops the ones it drops, at most `drop_concurrency` at a time ("Knobs"), and every drop's stop ends before its window begins, so no window counts one among its session ends.
Each phase's record gives how its step came by its sessions under `sessions`: `carried` from the step before, `started` before its schedule's clock, `dropped`, and `drops_started_at` and `drops_ended_at`.
A step's starts and carries before its clock run at most its run's session concurrency at once, 4 on the listener and 32 on a native run, and its record gives how they went under `session_start` (`SessionStartRecord`): that bound (`concurrency`), how many sessions it started or carried (`sessions`), when the first began and the last ended (`began_at`, `ended_at`) and that span in seconds (`duration_s`), their rate a second over it (`per_s`), and each one's time (`latency`).
A warm step's sessions are its snapshot's, which its start adopted ("Warm starts"), so its `session_start` counts them carried, with no start's time.
No measured window holds the start: each window begins at the ramp's end, after the schedule's clock.
The same seed gives the same carried population, since each step's sessions are its schedule's and its listener assignment depends on no population.
A step that drops a held role and keeps its holder is refused, since only a stop hands a role back.
A step that drops a session that holds a role is refused too, since the workload's record of the roles does not follow a stop's hand-back.
The run's end closes every session's connection and stops none: it hands back no role and deletes no session, since the cluster ends with the Job.
Each session's own registration is a keep-alive, sent only after 1.5 of its schedule's intervals with no registration, so a session its schedule registers on time sends none and the schedule's registrations alone make `registrations_per_s`.
That holds while 1.5 intervals are at most the listener's live window less one plugin heartbeat, 300 − 90 = 210 seconds, both read from `internal/contracts` (`SessionLiveWindow`, which the listener's `ENVOY_SESSION_LIVE_WINDOW` default is, and `SessionHeartbeat`, generated from the plugin's `SESSION_HEARTBEAT_MS`).
Past that bound, as in a phase that multiplies `live_sessions` alone, the session sends the plugin's heartbeat every 90 seconds instead and stays live through a missed one.
The one-times profile's keep-alive, about 148 seconds, stays, and the two-times and ten-times `live_sessions` phases send the heartbeat.
A keep-alive names the topics the session follows when it is sent, so it changes no consumer filter.
Each phase's `offered` counts the keep-alives of its window in `keep_alives_per_s`, apart from `registrations_per_s`.

### The native driver

`NativeSessions` (`sessions_native.go`) implements `Sessions` and `SessionConnections` on the native path, for a run with `driver: native`.
Every session operation goes through one interface, `NativeSessionOps`: a context's registration as catch-up makes it, its retirement, its live subject, its mailbox reads, its receipts and position writes, and its presence.
`NATSNativeOps` is its implementation with the harness's own NATS calls, so that the Go client library and the callout credentials can replace those calls in one place.
A native session holds one or more contexts, each a registration of the person scope of its projects, and each frame of its transcript names its context and the copy's own sequence in ENVOY_MAILBOXES (`MailboxSeq`).
A context's id is its session's and its scope's projects (`native.ContextID`), so each context of a session sees projects of its own: context 0 the workload's project, `LOAD`, and each context k after it `LOAD` and `LOADC<k>`, a project no message is under (`nativeContextProjects`).
A session registers with no listener: a move changes only its connection, and it holds no role.
A stopped session that starts again resumes each context after the last copy its previous run handled, as a client resumes, and writes its position at the revision that run left, so it reads no copy twice.

Before any program starts, the run provisions `internal/nativeaccounts`' shared layout: four JetStream store accounts (`MAILBOXES`, `NOTIFICATIONS`, `PRESENCE`, `STORE`) and the JetStream-disabled serving accounts (`FANOUT`, `ROLE`, `SERVING`, `SESSION`), with each user identified by its nkey.
The driver checks that the NATS image's `nats-server` reports the render's `-nats-version`.
`ApplyNativeSetup` applies each fixed native store through its owning account's operator connection, ENVOY_CONTROL among them, beside ENVOY_NOTIFICATIONS, and provisions the context-head source into ENVOY_NOTIFICATIONS.
ENVOY_CONTROL takes production's fixed settings (`topology.ControlFixedSettings`: a 48-hour age, deletes, purges and message TTLs refused, discard new, three replicas) with a stream identity of its own and `native_inputs.stream_limits.ENVOY_CONTROL` as its `max_bytes`.
ENVOY_NOTIFICATIONS refuses every delete and purge and allows no message TTL (`deny_delete`, `deny_purge`, `allow_msg_ttl: false`), as fan-out's rig makes it (`internal/fanout/fanouttest`): an authority validation record's claim holds only where age alone takes a message from the stream, and partition 0's owner proves one before its first pass.
Fan-out's user holds no `$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS`, while it keeps its delete of ENVOY_MAILBOXES, where it replaces its mailbox fences (`fanoutGrant`).
It creates the arm's notification durables from `scan.ConsumerConfig` or `router.ConsumerConfig` and the presence and position reader durable for every partition from `scan.ReaderConsumerConfig`, before any fan-out process starts.
`NATSNativeOps` uses the owning-account connection for each stream's head, mailbox, position and presence operations; only live subscriptions use session credentials.
The record keeps the setup and its changes in `cluster.native_setup`, with the projects fan-out is started with (`projects`), the configuration of ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and ENVOY_CONTROL as their leaders answer it (`streams`) and fan-out's grant (`fanout_grant`).
The driver then starts `native_inputs.replicas` replicas of `fanoutproto`, `fanoutproto-0` to `fanoutproto-<N-1>`, all as fan-out's one user in the isolated `FANOUT` account, each ready once it logs its start, with its projects (`ENVOY_FANOUT_PROJECTS`) and with the broker stand-in as its Cipher (`ENVOY_FANOUT_CIPHER_URL`) and as its Dispatch (`ENVOY_FANOUT_DISPATCH_URL`), waits within the ready timeout until every slot of the arm, each partition and on the read-once arm the router, holds its owner key, its copy fence and a partition's mailbox fence, and records that start (`cluster.fanout_start`: when the last was in place, or what was still missing, and each replica's requests from its first start, the owner keys' creation and the first fence installs among them); it then stops `native.stopped_replicas` of them with SIGTERM, the last started first, so that every phase runs with that many replicas stopped (`replica_stopped`).
Fan-out's projects are those of every context a session can hold, `LOAD` and `LOADC1` to `LOADC<c-1>` for a `native_inputs.context_cap` of c (`nativeFanoutProjects`), and the broker stand-in answers each `LOADC<k>` as it answers `LOAD`: public at revision 1 on Dispatch's membership route, and with `LOAD`'s repositories, which the run's ledger reads too, so no context's eligibility differs from its session's first context's.
Each authority pass reads all c projects and each context after a session's first names two in its record, so the run reads and stores more than a run of the workload's project alone would, never less.
Each replica runs in its own container `fanoutproto-<i>` ("Where a run runs"), whose `loadgen envoy-replica` the driver reaches as it reaches each `envoy-node`, by request files in the replica's control directory `/work/control/fanoutproto-<i>`.
For a start, the driver writes the replica's settings to `<control directory>/env`, 0600: a JSON object of paths and settings, never a credential, since the replica reads its seed and the broker stand-in's bearers, as its Cipher and as its Dispatch, from the 0600 files whose paths it names.
It writes the replica's proxies to `<control directory>/proxy.json`, 0600: for each NATS server, a loopback address of the pod that the replica dials (`ENVOY_FANOUT_NATS_URLS`) and the server's address, with no round trip, so the proxy adds no delay; the supervisor starts the proxies with the program's first start and keeps them for its life.
The proxies keep every request fan-out sends, from the program's first start: each PUB or HPUB's subject and the time the proxy read it, with the time and header status of the server's first message to its reply subject, and, where that message is an answer of at most 256 bytes that refuses the publish for room, the stream it names (`refused_for_room`): a JetStream store failure `maximum bytes exceeded`, which a stream at its byte limit answers, or `insufficient resources`, which a server whose store is full answers.
Every 5 seconds the driver takes them (`take-requests`, which holds back a request still awaiting its answer for up to 10 seconds) into the run's trace, and at the run's end it takes the rest (`take-all-requests`) and stores the trace beside the record as the artifact `fanout-requests.jsonl.gz`, one JSON request a line with its replica, so the record stays small however long the run.
The record names the artifact with the run's arm and its count of requests, and counts the requests whose subject names `envoy_admission`, which must be 0: each one fails the run (`cluster.fanout_requests`).
It also counts the requests that ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES or ENVOY_CONTROL refused for room outside the full-store phase, from its step's preparation to its settle's end, which must be 0 too: each one fails the run, named with its stream (`room_refusals`), since the run sizes each stream so that none refuses a write outside that phase ("The profiles file"); a refusal inside the phase, where `fill_mailboxes` holds ENVOY_MAILBOXES full, and one by a key-value bucket's stream count nothing.
The harness's own publishes of sources need no such count: a stream's refusal of one fails its step.
The trace times fan-out's copy writes: each publish on a session mailbox subject (`notifications.envoy.mailbox.session.>`), every copy and marker fan-out's copy writer stores, from the replica's proxy's read of it to the proxy's read of the server's first answer to its reply subject, its PubAck.
Each step's record gives those times over its steady window, from its ramp's end to its end, in all and by replica, with the run's arm: how many publishes, how many had no answer when the trace took them, and the answered ones' p50, p99, p99.9 and most in milliseconds by nearest rank (`phases[].copy_acks`, `PhaseCopyAcks`); at ten times the load they are the copy write's acknowledgement time the copy deadline is set from.
The proxy's own share of each time is measured once in each native run, at its start, with no load and before fan-out starts (`cluster.proxy_added`, `ProxyAdded`): the driver puts a delay proxy set to no round trip, as each replica's is, in front of the first server, and sends 1,000 requests of 2,048 bytes straight to that server and 1,000 through the proxy, alternately, each answered at once by a responder on the server.
The record keeps each client's time to its answer straight (`straight`) and through the proxy (`through`), the proxy's own record of each proxied request, timed as it times a copy write (`recorded`), and the proxy's record less the straight time at p50 and at p99 (`added_p50_ms`, `added_p99_ms`), which a reader subtracts from the copy acknowledgement times of the same percentile.
The measure runs in the driver's container, the replicas' proxies each in its replica's, on the same node, so it reads the proxy's code on that node, not each replica container's load.
The supervisor runs `/work/builds/fanoutproto` with those settings over its own environment, its standard output and error to `/work/out/fanoutproto-<i>.log`, and the driver reads that log for the start line.
A SIGTERM of a replica is the supervisor's `term` (SIGTERM, then SIGKILL after 20 seconds), a SIGKILL its `kill`, a pause and a resume its `stop` and `continue`; each `term` and `kill` answers how the program ended, which is the replica's Wait result, and its program's output streams reached their ends by then, since the supervisor reads them through pipes to their ends before it answers.
The supervisor's `trace-on` and `trace-off` send the program SIGUSR1 and SIGUSR2, which turn fanoutproto's decision trace on and off.
Each replica starts with the `decision_trace` of the phase it starts in, as `ENVOY_FANOUT_DECISION_TRACE` in its settings, and at the start of each phase after the first the driver sends every running replica that phase's `trace-on` or `trace-off`, also where the state does not change, so that each replica logs its "fan-out decision trace" line in every phase.
Each step's record gives the trace in `decision_trace`: `intended`, its phase's `decision_trace`, and `observed`, read from the replicas' own lines alone: `on` or `off` where every replica running at the phase's start logged that state in each such line since the phase's switch, and `unknown` where one logged none, its lines or two replicas disagree, or its log cannot be read.
A replica whose program still runs when the run ends, as on a run that ended before its end stop, is ended by its supervisor's `term` in the shutdown evidence, before its log is stored.

Each step lays out its sessions' contexts and the subject of each message so that each message of a family reaches the number of recipient sessions its histogram drew, every context of each, as production's histogram counts a message's recipient sessions, through that family's own routing class (`planNative` in `workload_native.go`).
A topic family's message goes on a subject that every context of exactly that many sessions follows; a GitHub event goes on a repository that every context of exactly that many sessions follows and that the broker stand-in answers for the workload's project; direct mail and a sender notice name one session, so they go to a live session in turn, under the workload's project, which every context of it sees, where the draw is 1, and under a project no context sees where it is 0, and a draw of more than one fails the step, naming it.
A GitHub event names its repository in its payload as the edge listener's does: the step's message and the full-store burst each store the edge listener's envelope of a push (`contracts.GithubEnvelope`), from the source `github`, on the event's subject, with a payload whose `repo` is the audience repository the subject names (`nativeSource`), since fan-out reads a GitHub event's repository from its payload alone (`githubevent.Repository`) and the ledger reads it from the subject.
A family that fan-out copies nowhere is stored at its rate with no recipient, on a subject of that family that the run's ENVOY_NOTIFICATIONS stores: an exception on a team topic's exception lane, a resume or takeover record on its own lane, and the family no row of `bus.SubjectFamily` names (`other`) on the harness's own lane `notifications.load.>`, which the run's ENVOY_NOTIFICATIONS carries beside the provisioning table's row, as the listener run's stream does, and which fan-out classifies under no row.
A draw that no context set can meet, or that is above the context cap, fails the step, naming it.
Each source of a routed family, a step's, the full-store burst's and the margin ladder's alike, stores its family's body ("The profiles file"): the driver pads the envelope's summary so that the data the stream stores is that many bytes (`nativeWorkload.source`), and a source whose envelope is already longer fails, naming its family and its body; a family with no copies stores its source as it is.
The absent sessions are sessions of their own that read nothing, each holding the contexts its draw from `contexts_per_session` gave it, so each copy to them is retained, never received.
Before a step's clock the driver stops the absent sessions the step no longer names and starts those it adds, then the schedule's sessions, each 32 at a time (`nativeStartConcurrency`, `startAbsent`), and the step's drops stop as many at once where `drop_concurrency` names no other count.
A warm step starts none of them: its start adopted its snapshot's sessions, and its clean-start check waited for fan-out to reach the restored stream's end ("Warm starts").
A start of three contexts took 87 ms at the median one at a time on the deciding run's cluster, and four at a time started 41 sessions a second (run `load-p1-s20905-261225-041512-f2b6`), which leaves a 101,080-session step over 40 minutes of starts; 32 at a time takes it to minutes.
Those starts can write their registrations faster than fan-out takes them, so a native step's clock waits for fan-out to catch up (`waitCatchUp`): once its last start has ended, the driver reads ENVOY_NOTIFICATIONS' last sequence at its leader, then every half second the committed checkpoints in `envoy_fanout`, until the arm's rule holds (`catchUp`).
On the scanning arm every partition's checkpoint is at or past that sequence, since each partition scans every source.
On the read-once arm a partition sees only the sources the router routes to it, so the router's checkpoint is at or past that sequence, and each partition's is at or past the last source the router routed to it at or below that sequence; a partition the router routed none is caught up, and no tail or heartbeat of the router's is needed to move its checkpoint.
The router's routes are its own record: each copy step it sends a partition's owner (`router.Route`, on `router.RouteSubject`) passes a replica's delay proxy, which keeps the step and the source its body names (`ProxyRequest.Step`, `Seq`), and once the router's checkpoint has passed the sequence, the driver takes the replicas' requests into the run's trace and reads each partition's last routed source from it (`requestTrace.routedThrough`).
The reading fails closed, since a proxy's restart, a relay past it or a lost entry can drop a route from the trace: each replica's log counts every route step it sent, copy and commit, from its program's start (the counts line's `routes`, each 30 seconds), and the driver takes each replica's newest such line since the router's checkpoint passed the sequence, or its last where its program ended, logged with no route step of it read within a second (`routeQuiet`), and compares it with the steps the trace read by then (`routesComplete`).
Until every replica's line counts no more steps than the trace read, no partition is caught up, so a step whose trace lacks a route fails with `catch-up not reached` at the bound, and the record keeps each line compared (`route_counts`).
The wait is bounded at 15 minutes (`catchUpBound`); a step still behind then fails before its clock with `catch-up not reached`, naming what was behind and the sequence, and no schedule is measured from the backlog.
The record gives the wait under `session_start.catch_up` (`CatchUpRecord`), on a warm step the clean-start check's: its bound, when it began and ended and its length (`bound_s`, `began_at`, `ended_at`, `wait_s`), the sequence (`last_source`), each checkpoint as it ended (`checkpoints`, `router`), on the read-once arm each partition's last routed source beside them (`routed_through`), and whether the rule held (`reached`), so the clock's start, `started_at`, follows the starts' registrations into every partition.
The step counts its key-value writes from the clock's start, after the wait (`kv_writes_from`), since the start window is the harness's setup burst of registrations, so `kv_writes_per_s` holds none of them; production's session churn falls inside the schedule and counts.
`nativeLedger` (`recipients_native.go`) is the run's record of who may receive each stored message, from the registrations in force when it was stored, and the counts read it in place of the listener's ledger.
At a native step's end, after its settle, the lost-delivery guard reads each delivery the step's count finds lost from its recipient context's mailbox at ENVOY_MAILBOXES' leader, through the harness's operator connection, from the first message stored at or after the delivery's source (`countNativeDeliveries`): fan-out's copy of the source, which names the source by its `Envoy-Source-Stream-Id`, `Envoy-Source-Seq` and `Envoy-Origin-Subject`, and its `repository_withheld` marker of the source, whose `Nats-Msg-Id` carries the id `native.FanoutMarkerID` derives from the source's position and the mailbox.
Each lost delivery's entry gives what the guard read (`lost_deliveries[].copy`): `stored`, with the copy's `mailbox_seq` and `stored_at`, `absent`, or `unreadable`, with the read's `error`, and the marker's `withheld_marker_seq` where the mailbox holds one; the phase counts the entries in each state (`lost_copies`).
A GitHub delivery whose recipient holds the marker counts `withheld` in the phase's `counts`, not lost, where ENVOY_NOTIFICATIONS' pass records (`notifications.envoy.authority.pass`, read at its leader through the operator connection) show that no pass fresh enough covered any project through which the context takes the source, by fan-out's freshness rule (`protocol.FreshnessWindow`, `nativePassStale`); any other marked delivery counts lost.
The guard reads nothing of fan-out's trace or logs, so the count stays the run's own.

On a native run `kill_delivering_replica` reads `envoy_fanout`'s owner records just before the kill and SIGKILLs one replica, which its `owner` names the role of: on the scanning arm, the replica that owns the partitions of the recipients of the messages in flight; on the read-once arm, the replica that holds the larger partition share, the most `owner.<p>` keys, a replica that holds no `owner.router` on a tie, or with `owner: router` the holder of `owner.router`, each in a run of its own.
Its record gives the owners before and after, the role it took its target for (`target_role`) and whether that replica held the other role too (`held_other_role`), as where one replica holds both and the partition run's kill takes both, and, for every partition the kill affected, the time from the kill until one of its sessions receives a frame again (`partitions_resumed_ms`).
It also measures each affected partition's takeover as the fan-out prototypes' replica-loss tests do (`partition_takeovers`, with the longest in `partition_takeover_max_ms`), from the latest last renewal among the liveness keys the partition's first copy waits for (`waits_for`): its own where the kill took its owner, and the router's where the kill took the router, since no partition copies until a router is back.
Each renewal is the key's newest revision at the liveness stream's leader, read once the killed replica has exited, with the replica that made it; the takeover runs to that partition's first copy after the kill on a mailbox of any of its sessions, as the mailbox stream's leader stored it; a marker is no copy, and a copy the killed owner wrote under its own mailbox fence that the stream stored after the kill is not the takeover's.
For every liveness key whose holder the kill killed, the router's among them, the record gives its last renewal before the kill and the replica that made it, each survivor's first liveness read after the kill that the server answered 404, which is when that survivor found the key gone, and the start of its takeover, a survivor's first request after the kill that reads or writes the slot's owner key (`killed_keys`).
At the run's end the record holds, for each partition, the largest of each of the counts line's per-partition maps that any replica reported, null where fan-out reported none: unsettled sources (`cluster.fanout_max_unsettled`, fanoutproto's `max_unsettled`), commits a second (`cluster.fanout_max_commits_per_second`), live nonces (`cluster.fanout_max_live_nonces`) and nonce markers (`cluster.fanout_max_nonce_markers`).
The record holds the survivors' requests from just before the kill until the affected sessions' frames came or the bound passed, by replica, from the run's trace (`takeover_requests`), so the run shows which requests precede each `$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES` and each state read of the takeover.
`reconnect_all` closes every session's live subjects at once; each reconnects and reads its mailbox from its position.
`paused_former_holder` pauses (SIGSTOP) a replica that owns partitions until another replica takes them, publishes to its recipients while it is paused, and then resumes it, so the copy and mailbox fences must refuse its writes.
The moment of a kill or a pause opens a window of each replica's container to the end of its step, beside the step's steady window, so the record holds the survivor's CPU and memory after the fault ("R3: counts, times and reads").

### Offered load

Every offered load of a native run is open loop with a bound (`offered_load.go`): a step's schedule's messages and the margin ladder's added sources alike are each issued at their scheduled instant, without waiting for the answers of those before them, so a slowed cluster's late PubAcks leave the offered rate unchanged and the run measures the cluster, not the driver's wait.
At most a bound of publishes are awaited at once: the schedule's busiest one second's publishes times the publish's ack deadline, the JetStream client's default request timeout of 5 seconds, rounded up (`offeredBound`), so a cluster that answers each publish within its deadline never brings the load to it; the ladder's added sources take the margin step's own bound.
Each publish runs under that deadline, and a publish error fails the step, as a publish the schedule awaited did; the failure names the publish, its instant and its issue.
A publish that falls due while the bound are awaited waits for a slot and is issued late: each such wait is a moment at the bound, kept with its start, its duration and the publishes holding the slots as it began, at most the 3 oldest by issue (`boundHoldersKept`), each with its name, its instant, its issue and how long it had gone unanswered, and a count of the rest, so that a long stall names what stalled without growing the record; the publish's later timings, its answer time among them, start at its issue.
A window is driver-limited only where the load was at its bound in it and issued under 95% (`marginLimitedShare`) of the publishes due there; a window that never reached its bound is not, whatever it offered, since only the bound holds the driver back.
Each step's record gives its offered load under `offered_load` (`OfferedLoad`): the bound and its basis (`bound`, `busiest_per_s`, `ack_deadline_s`), how many publishes it issued and the most awaited at once (`issued`, `in_flight_max`), each moment at the bound and their total (`at_bound`, `at_bound_s`), each publish's issue delay, from its instant to its issue, in milliseconds (`issue_delay`, whose p99 and most show whether any timing started late), and over the steady window, from its ramp's end to its end, the publishes due and issued there and whether it was driver-limited (`due_in_window`, `issued_in_window`, `driver_limited`).
The margin ladder's record gives its added sources' offered load the same way (`margin.offered_load`, from rung 0's start to the last rung's window's end), and each rung how long the load was at its bound in its window (`rungs[].at_bound_s`).
A step's scheduled registrations, on the listener and on a native run alike, are an offered load of their own (`ScheduleRunOptions.Registrations`): each registers its session at its instant through an open loop bounded the same way from the schedule's busiest second of registrations, named by its session and offset, so one registration whose answer stalls delays no later one, and the step's record gives them under `registration_load`, `null` where it schedules none; the other operations of a schedule still run in turn.

### Warm starts

A native phase whose population differs from the phase before's starts fan-out warm, from a snapshot of that population that fan-out has fully taken (`native_warm.go`, `native_snapshot.go`), so the phase measures its profile's load and not the catch-up of its sessions' registrations.
A 101,080-session step of the measured version writes 909,720 registration sources at once, its sessions' contexts each storing three head records (`registrationSourcesPerContext`), and one scanning partition took them at about 70 a second, over 3 hours; production finds its sessions registered long before, and its churn falls inside the schedule.
A run's first phase starts warm, since the run's cluster starts empty, and so does each phase whose version, scale, axes or margin differ from the phase before's, since those draw its population (`nativeWarmPhases`); any other phase carries the phase before's sessions and starts as "The native driver" says.
So each phase of a `load-p<n>-s20903.yaml` starts warm, its full-store phase from the one-times snapshot after the ten-times phase.

- **The population.**
  Every draw of a native population, each live session's topics and contexts and each absent session's contexts, uses seed 20903's streams whatever the run's seed (`nativePopulationSeed`), so the three engineering seeds of one arm and count restore one snapshot.
  The audiences of each family and recipient count are laid out as min(8, ⌈E⌉) groups, E being the messages of that family and count that a 17-minute schedule expects (`nativeLayoutOf`).
  The population's digest is the SHA-256 of each session's kind, id and topic count and each of its contexts' projects and follows (`populationOf`); the record gives it beside the key of its draws, its sessions, absent sessions, contexts and registration sources, and its follows a session beside the profile's `topics_per_session` (`NativePopulation`).

- **The snapshot's id.**
  A snapshot's id is the SHA-256 of its identity's JSON (`SnapshotIdentity`): the snapshot's format, the arm and partition count, the version, scale, axes and margin, the population's digest, the `fanoutproto` commit and settings, the native inputs, the `nats-server` version and the repositories the broker stand-in answers.
  So one snapshot serves every run whose phase has its identity, and a change of any part names another snapshot.

- **Building one.**
  `envoy-job render -snapshot-build <phase>` renders a native run file as the build of that phase's snapshot (`native.snapshot_build`), with a run id that begins `snap-<phase>-`; the render refuses it beside `-gate-only` and where the snapshot's index exists, naming the run that built it.
  The build runs that phase alone, from the run's empty cluster, and runs no schedule: it starts every session of the population, live and absent, 32 at a time, and waits for fan-out to take every registration by the arm's rule (`waitCatchUp`), with no bound but its attempt's deadline less `snapshotBuildTail`.
  It then waits, within 10 minutes, for the quiet point: the position and presence buckets unchanged for 10 seconds, and each of fan-out's durables on ENVOY_NOTIFICATIONS, the readers of those buckets and the durable through which `KV_envoy_context_records` is sourced into ENVOY_NOTIFICATIONS with nothing pending and nothing awaiting its acknowledgement (`waitQuiet`, `snapshotQuietDurables`).
  That source's durable acknowledges by flow control, about a second after each burst, and a restore delivers again every head past its acknowledged floor, which ENVOY_NOTIFICATIONS would store a second time.
  At the quiet point it stops every replica of fan-out, keeps each session's state (each context's registration in force, head key and reading), each slot's committed checkpoint and the stores' stored kinds, and snapshots each stream of the stores with its consumers through `$JS.API.STREAM.SNAPSHOT`: `KV_envoy_context_records`, ENVOY_NOTIFICATIONS, ENVOY_CONTROL, ENVOY_MAILBOXES, `KV_envoy_fanout`, `KV_envoy_fanout_liveness`, `KV_envoy_presence`, `KV_envoy_session_positions` and `KV_envoy_transfers` (`nativeSnapshotStreams`); a store account that holds another stream, or lacks one of these, fails the build.
  The record's `cluster.snapshot_build` gives the phase, arm, partitions and scale, the population and its kind (`load`, or `margin` where the phase raises partition 0), the commits, the run and its attempt's folder, when the build began and ended, the registration sources fan-out took and their rate from the first start to the catch-up's end (`sources`, `sources_per_s`), the catch-up, the quiet point, the snapshot's id, manifest, index and bytes, and its error, null where it built.
  The build's catch-up and rate are setup, a diagnostic and never a criterion.

- **Where snapshots live.**
  A build writes each stream's archive in objects of at most 64 MiB (`snapshot/<stream>/part-<n>`), the sessions' state (`snapshot/sessions.json.gz`) and the manifest (`snapshot/manifest.json`) under its attempt's folder, and then the snapshot's index, `gs://<bucket>/results/<folder>/envoy-harness/snapshots/<id>.json`: the manifest's object with its generation and SHA-256, the build run, the quiet point and the archives' bytes.
  Each object is written once ("Where they go"), so a snapshot's index names one build, and a build of a snapshot whose index exists is refused: building it again takes removing its index first.
  The render of a native run that is neither a gate nor a build reads each warm phase's index by the id its identity gives and stages it in the run file (`native.snapshots`: the phase, the id, the population, the manifest, the build run, the quiet point and the bytes), and refuses a warm phase whose snapshot no build has made, naming the phase, the id, the population and the `-snapshot-build` to render.

- **Restoring.**
  Before a warm phase's clock the driver refuses a staged snapshot that is not the phase's population's, by its id and its digest, reads its manifest at its generation, and refuses a snapshot older than 40 hours from its quiet point at the restore (`snapshotMaxAge`, inside ENVOY_CONTROL's 48-hour age), or one that holds a message a stream's age removes before the run's deadline, the liveness bucket excepted, whose keys age out in seconds; the refusal says to build it again.
  It reads the archives into the work volume once a run, however many of its phases restore them, and the sessions' state, each part checked against its size and SHA-256.
  It then runs the warm start's four steps in order (`runWarmStart`); a step that fails stops the rest and the phase's clock, naming the step, and the clock starts once all four have ended:
  1. `stop`: it ends every replica of fan-out with its supervisor's `term` and takes their proxies' requests into the run's trace.
  2. `restore`: it stops its own reader of ENVOY_NOTIFICATIONS, deletes every stream of the stores and restores each from its archive through `$JS.API.STREAM.RESTORE`, `KV_envoy_context_records` first, since ENVOY_NOTIFICATIONS sources it, each until its leader holds the snapshot's identity, last sequence, messages and consumers, and its first sequence where it holds a message, with every replica current (`restoredAsSnapshot`); an empty stream's first sequence names no message, and a restored empty stream reads 1 where its snapshot read 0.
  3. `start`: it adopts the snapshot's sessions on a new driver, 32 at a time, as clients that outlived fan-out's restart, each context with its registration, its head key and its reading and its live subject open unless absent, writing no registration, retirement or presence (`adoptSession`); it reads ENVOY_NOTIFICATIONS again from the restored last sequence, starts every replica of fan-out, waits until each slot's owner key and fences are written past the restore (`reacquired`), and stops the run's stopped replicas.
  4. `check`: the clean-start check, below.

- **The clean start.**
  Fan-out must start on the restored stores as after an ordinary restart, so the check fails the step with `warm start broken`, naming each break (`CleanStartRecord.err`), where:
  a restored stream's identity (`bus.StreamIDMetadataKey`) is not its snapshot's, or a stream holds a recovery record or one that does not decode (`judgeStreams`);
  partition 0 stores no pass record after the restore, or a slot does not reach the restored stream's end by the arm's rule (`waitCatchUp`), within `nativeWarmStartBound`, 10 minutes, for the whole check;
  a slot's committed checkpoint names another identity of ENVOY_NOTIFICATIONS or ENVOY_MAILBOXES than the restored stream's, names a restore (`recovery_id`, `restored_through`), lies behind the snapshot's, or is gone (`judgeCheckpoints`);
  or fan-out wrote a `stream_replaced` or `retention` gap marker or a `rebuild_complete` marker into ENVOY_MAILBOXES since the restore (`judgeMarkers`).
  After the phase's step (`finishWarmStart`), the step fails `warm start broken` too where its stored kinds count more of those markers in ENVOY_MAILBOXES than the snapshot's, where a replica logged the router's line of a checkpoint a restore took back since the warm start began, or where the first source stored after the clock with a recipient that reads did not reach each such recipient's frames with no gap before it.

- **The record.**
  Each warm phase's record gives its start under `warm_start` (`WarmStartRecord`), and `cluster.warm_starts` holds each from its beginning, so a start that fails still shows: the phase, the snapshot's id, population and build run, its quiet point and age at the restore (`quiet_at`, `age_s`), each step with when it began and ended, the archives' bytes and the seconds of their read from storage and of the restore (`download_s`, `restore_s`), each stream as restored with its identity, sequences, messages, consumers and seconds, the sessions adopted, fan-out's start, the clean start (`clean_start`: `clean`, each stream's identity and recovery records, each slot's checkpoint beside the snapshot's, partition 0's first pass record, the catch-up, the markers since the restore and after the phase, the first source's copies and each break), its error, and the snapshot's stored kinds, from which the fan-out table counts the phase's growth ("The fan-out table").

### The full-store phase

The first load file of seed 20903 at each partition count, `load-p<n>-s20903.yaml`, runs a third phase after its `ten-times` phase, `full-store`, at scale `"1"` with `ramp: 0` and `duration: 11m`, whose one event is `fill_mailboxes` at its start with `hold: 1m` and `drain_bound: 10m`; each arm's short file, `short-p2-s20903.yaml`, runs the same phase after its one-times phase ("The native run files"); no other file holds it, the repeat file of that load, `load-p<n>-s20903-repeat.yaml`, among them, and no planted fault falls inside it.
The phase runs at one-times load, never inside the measured ten-times minutes, so `drain_finished` reads as a plain check that copying resumes and finishes once the store frees, at no drain time coupled to the partition count.
A run file that names `fill_mailboxes` on a run on the listener, without a positive `hold` and `drain_bound`, with `at`, `hold` and `drain_bound` past its phase's end, or beside another event or a fault in its phase, is refused.

`fill_mailboxes` (`native_fill.go`) reads ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS with `deleted_details` (`streams_before`), refuses an ENVOY_MAILBOXES that does not discard new writes at its limit, since then the edit would delete, and sends ENVOY_MAILBOXES' whole configuration, as `STREAM.INFO` answers it in raw JSON, back by `STREAM.UPDATE` with only `max_bytes` changed, to the bytes the stream stores then, so the stream is full at once and refuses every copy.
Both edits keep `metadata`, from which the copy writer reads the stream's identity, and `allow_atomic`, which `nats.StreamConfig` drops; neither goes through `topology.Apply`, which never lowers a byte limit.
While the stream is held full, beside the one-times load, the driver stores a burst into ENVOY_NOTIFICATIONS through `publishOffered`, taking the step plan's routed subjects in turn, each only while a partition it reaches is short, until every partition has had at least 4 × `Batch` of the burst's sources, a source counting once for each partition it reaches by the contexts `nativeLedger` gives it (`native.FanoutPartition`); `Batch` is the `fanoutproto` build's `ENVOY_FANOUT_BATCH`, else `scan.DefaultBatch`, 256.
At one-times load a partition getting under about 4.3 sources a second never fills a window of 256 in the hold's minute, so without the burst its M would stay at the tick rate; the burst is the phase's own load, inside the `full-store` step that no criterion reads, and the record gives each partition's share of it.
Once `hold` has passed since the edit and the burst is stored, the driver reads each partition's burst sources above the checkpoint that gates its copies (`backlog_at_drain`: its own checkpoint on the scan arm, the router's on the read-once arm, where the window clause reads the router's backlog), just before the raise, so a checkpoint commit the raise lets through is no part of the backlog at the drain's start; it then sends the provisioned limit back, reads ENVOY_NOTIFICATIONS' last source, and drains: it reads every partition's committed checkpoint, and on the read-once arm the router's, at `envoy_fanout`'s leader every half second until each passes that last source (`drain_finished`) or `drain_bound` has passed since the raise.
Through the drain an ordered consumer of the checkpoint keys counts each partition's and the router's commits by the second (`checkpoint_commits_per_s`), and `m` is the router's on the read-once arm and the most of the partitions' on the scan arm.
Each replica logs "fan-out prototype window counts" every second, each line with `window_start` and each partition's largest count of decided sources above its committed checkpoint over its window, which ends at the line's `time`, the router's own count under its slot's key on the read-once arm; after the settle the record takes, for each partition and the router, the largest of every replica's lines whose window lies inside the phase, from `window_start` at or after the phase's start to the line's time at or before the settle's end (`window_max_above_checkpoint`, the router's as `router`, `null` where no window lay inside the phase), so a larger count earlier in the run, as a takeover's catch-up leaves, is no part of it.
The hold, the raise and the drain run beside the step's load, since the schedule's actions run in turn; the step awaits the drain at its end and then settles until the later of the drain's end and `settle.bound` after the phase's end, polled as every step's settle is, so a copy checkpointed in the phase's last second still gets the usual wait for its receipt.
Where the drain did not finish, a delivery with no frame at the settle's deadline whose source is above its partition's committed checkpoint, or the router's, which a source above has no partition yet, counts as `owed` in the phase's `counts`, not as lost (`FullStoreDrain.owes`); with `drain_finished` true every such delivery is lost, and `sources_above_checkpoints`, how many sources the lowest checkpoint had not passed, is 0.
After the settle the full-store guard reads both streams again (`streams_after`), takes every request the replicas' proxies hold, those awaiting answers too, and holds each sequence gone from a stream during the phase, the `deleted_details` entries new since the first read and every sequence below the new `first_seq` that the first read still held, since a delete of the oldest message moves `first_seq` rather than listing it: on ENVOY_MAILBOXES a gone sequence must be one a replica's traced `$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES` named (`traced_deletes`), and from ENVOY_NOTIFICATIONS nothing may go; any other gone sequence fails the run (`fullStoreGuard`), and the record gives each stream's gone sequences, those excused and the verdict (`gone`, `guard`).
Copies and markers carry a `Nats-TTL` of 72 hours, so no message expires within a run.

### The stored kinds

At each native step's end, once its measures are collected and before the next step starts, so that it adds nothing to any step's requests, durable objects, stream bytes or memory, the driver reads ENVOY_MAILBOXES, `KV_envoy_fanout`, `KV_envoy_fanout_liveness`, `KV_envoy_session_positions`, `KV_envoy_presence` and ENVOY_CONTROL whole, and ENVOY_NOTIFICATIONS through fan-out's own subjects alone: its copy fences, authority, pass and index records, retirement requests and wake lanes (`native_kinds.go`, `readStoredKinds`).
Each store is read through the operator connection of its own account (`storeConnection`), since the stores sit in store accounts no import joins and a native run's observer creates no consumer, with a headers-only ordered consumer that stops at the last sequence the stream held when its read started, counting nothing above it, or once nothing is pending, and is deleted when its read ends.
A step's whole read ends within 5 minutes (`storedKindsReadBound`), a store not read by then keeping its error, and a native run's duration holds that bound once for each step, beside its phases and its settle bound, so the read cannot carry a run past its deadline.
Each message's bytes are its stored size (nats-server's `fileStoreMsgSizeRaw`, `softlimit.StoredSize`): its subject, its headers without the `Nats-Msg-Size` line the delivery adds, that line's value and 34 bytes of record overhead, or 30 where it was stored with no headers, as a KV put of a liveness renewal is; so the bytes of a store read whole, its messages of no kind among them, are its `STREAM.INFO` `bytes`, while ENVOY_NOTIFICATIONS, read filtered, makes no such sum.
The read matches each message and key against one closed list of kinds, each by its form (`storedKindRows`): each row of `topology.FanoutPersistedKinds()`, its several kinds by name (each mailbox marker kind by `Envoy-Marker` and `Envoy-Gap-Kind`, the nonce key and its purge marker, a record and a validation record, a pass copy and a validation record); copies, which that list has no row for, a message of the session mailbox's form with no marker header, split by their source's origin: a burst copy is a copy of a burst source (`Envoy-Source-Seq`), a late copy any other copy stored during the full-store phase; the load's receipt and presence writes; and fan-out's wakes and readiness report.
A repair copy of a pass record carries a pass record's headers and counts among the records.
Each phase's `stored_kinds` gives each kind's count, bytes and largest complete stored record (`largest`, its stored size as above) inside the full-store phase, stored at or after its start (`full_store_from`), and outside it, every kind of the list among them, and each store's messages of no kind with up to 20 of their subjects; fan-out reports no kinds of its own, so a message it writes by mistake shows as no kind.
The same read of ENVOY_MAILBOXES gives the step's `copy_lag`: each copy's stored time less its source's, over the copies of the sources stored in the step's steady window.
It also gives the step's `hot_recipient`, delivery spec v63's hot recipient over the steady window (`readHotRecipient`): the session the window's publication log offered the most copies, each context the ledger gives a source counting one, the lower session id where sessions tie; its offered copies a second over the window; the lag of its copies, the `copy_lag` read cut to its session's mailboxes; and the storage-to-receipt time of its deliveries to its contexts that are not absent, the deliveries `counts` counts cut to its session.
A margin rung reads its own hot recipient over its window the same way.

### The fan-out table

`loadgen envoy-judge fanout-table <results.json>...` writes, as JSON, the fan-out benchmark's results table (`fanout_table.go`, `FanoutBenchTable`): one row for each record, of one arm, partition count and seed, with the raw value of each criterion, and no mark applied.
It reads each measured phase, `one-times` and `ten-times`, from its own record alone: its counts and receipt latencies, its deliveries a second over its steady window, the copies ENVOY_MAILBOXES gained since the step before's read, the harness's stored publishes' answer times, its key-value write rates and stream bytes read, each stream fan-out writes at its end, each replica's steady window of its step, each NATS server's `memory.current` at its step reads (`steps[].servers[].memory_current_bytes`, never the whole run's peaks) and its decision trace.
Each measured phase's row also holds these columns, each from the phase's own record and step:

- `kinds`: for each stored kind, the count and bytes it gained from the step before's read of its store to this step's read of it, that interval (`from`, `to`, `interval_s`), each a second (`count_per_s`, `bytes_per_s`), and the largest complete stored record the step's read found (`largest`); a run's first step has no read before it, so its interval runs from its phase's start and its gains count every message stored since the run's setup made the stores; a warm phase's step starts on its restored snapshot, so its interval runs from its phase's start and its gains count from the snapshot's read at its quiet point (`warm_start.stored_kinds`).
- `nats_cpu`: each NATS server container's peak and mean CPU in cores over the step's steady window (`processes[].container.windows`).
- `copy_lag`: the step's copy lag, each copy's stored time less its source's (`phases[].copy_lag`).
- `hot_recipient`: the step's hot recipient as recorded (`phases[].hot_recipient`, "The stored kinds"): its `session_id`, `offered_copies_per_s`, and its `copy_lag` and `receipt_latency`, each with its `count`, `p50_ms`, `p99_ms` and `max_ms`; `null` where the step recorded none, never 0, which the fresh reader reads as not measured; the table applies no mark, so the 2-second limit on both p99s, delivery spec v63's "Hot recipient: copy lag and healthy-recipient receipt p99 at most two seconds, with the offered hot-recipient rate stated", is the reader's.
- `jetstream_api_requests`: the replicas' JetStream API requests over the step's steady window, by family and a second (`phases[].jetstream_api_requests`).

It leaves the `full-store` step out of every criterion and every per-step and per-process measure, and reads from it only its correctness counts, `drain_finished`, its arm's window clause (`window_max_above_checkpoint`, never the whole run's maxima, and `backlog_at_drain` with the drain), M, the copy-fence versions stored inside it, from which F is taken, and its stored messages and keys by kind, in rows of their own; the retained bytes of each store are the largest bytes outside the phase that any step's read found (`retained`, `retained_bytes`).
Both read-once values are written at every count, whatever its ten-times values, since the table marks nothing.
It refuses, naming each record and why, a record without the deciding mark (`native.deciding`), one whose decision trace was not observed `off` in a measured phase, one whose ENVOY_CONTROL, as the native setup read it back (`cluster.native_setup.streams`), allows deletes, purges or per-message TTLs, one whose `drain_finished` is true while sources stay above the checkpoints, one with a stored message of no kind, in or outside the phase, or a step whose read of the stored kinds is missing or failed, and one whose `margin` holds no rung 0.
It reads each record with its run's trace, the artifact `cluster.fanout_requests` names, from `artifacts/` beside the record, as the run stores it, and refuses a run whose trace does not open or does not read whole.
The command takes the records after the subcommand's name, before `envoy-judge`'s flags are parsed, since a check's flag set requires `-check` and refuses arguments.

Each row also holds each of its run's kills (`kills`): its phase, the replica it killed, the role it was taken for and when, and for each partition it affected (`partitions`) that partition's takeover time (`takeover_ms`, `partition_takeovers[].ms`) and the state read of each slot whose liveness key the takeover waits for (`state_reads`): the survivors' requests from the kill on whose subjects filter or first `multi_last` subject names a key of that slot in `envoy_fanout`, by the key forms of the driver's closed list, from the first one's read to the last answer (`started_at`, `ended_at`, `ms`), and that time's share of the takeover's (`share`).
A state-read request whose key names no one slot, such as a filter that leaves the partition open, is listed apart (`state_reads_of_no_one_partition`) and given to none.

Each row of a margin run holds its margin rows (`margin`, null for a run that climbed no ladder), read from the record's `margin` alone, with no mark applied and no margin value computed, since the fresh reader applies the marks and names the margin's rung:

- `step` and `seed`: the ladder's step, ×1.25, and the run's seed, at the head of the margin rows, so that every reading carries both labels.
- `partitions`: the count of partitions, by which rung 0's readings are divided.
- `o_copies_per_s` and `o_bytes_per_s`: the o the ladder recorded, the offered per-partition rate.
- `rung_0_offered_copies_per_s_over_count` and `rung_0_stored_copies_per_s_over_count`: rung 0's offered and stored copies a second over every partition (`all_offered_copies_per_s`, `all_stored_copies_per_s`), each divided by the count, beside o.
- `rung_0_behind`: whether rung 0 stored under 90% of the copies it offered by those readings, the rule every rung's partition 0 is read by, so that copies still in flight at a window's edge never fail a rung 0 that keeps up.
- `rungs`: each rung's raw values as the ladder recorded them (`margin.rungs[]`), with partition 0's sustained copies and bytes a second (`sustained_copies_per_s`, `sustained_bytes_per_s`), each what it stored in the window but never more than the window offered it, so that an earlier rung's backlog a window stores adds nothing to the rate partition 0 sustains.
- `rungs[].publish` and `rungs[].fanout_streams`: each rung's sender latency, the answer times of the harness's publishes answered in its window, and each stream fan-out writes as its leader answered as the window ended, raw as the ladder recorded them, as a measured phase's `publish` and `fanout_streams` are.
- `rungs[].hot_recipient`: each rung's hot recipient over its window, raw as the ladder recorded it, as a measured phase's `hot_recipient` is, and `null` where the ladder recorded none.
- `stop`: the ladder's stop, `behind`, `driver_limited` or `ceiling`.
- `correctness`: the whole ladder's lost, owed and twice-delivered deliveries, read once after its final drain.
- `no_margin`: each reason the ladder measures no margin that the table sees without a mark, rung 0 `behind` or a correctness count above zero or not read, and none otherwise.

Beside its rows, the table holds each arm's readings pooled across every record of the arm, each partition count and seed (`arms`), each a quantile by nearest rank in milliseconds (`ms`) with the count of times it is taken from (`count`); below 1,000 times, R2's floor, a reading is `short` and its `ms` null, never a value that could pass, and a request no answer came for has no time:

- `takeover_round_trip_p99`: the p99 of a request's round trip, from its proxy's read to its answer, over each survivor's requests from each kill in a phase at scale "10" that climbs no margin ladder on (`events.kill_delivering_replica[].takeover_requests`).
- `mailbox_fence_delete_answer_p999`: the p99.9 of the answers to fan-out's mailbox-fence deletes (`$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES`) that each run's trace holds from the start to the end of each of its phases at scale "10" that climbs no margin ladder, since a phase whose events hold `raise_partition` raises a partition past ten times.

`loadgen envoy-judge fanout-table -make-record <scan|router> [-out-dir <dir>]` writes the made runs of an arm, each built from the harness's own section types: `testdata/fanout-table-record-<arm>.json`, a deciding run at 2 partitions with its three phases, `testdata/fanout-table-record-<arm>-kill.json`, a deciding run of the arm's worst kill at ten times, as its kill file runs it, and `testdata/fanout-table-record-<arm>-margin.json`, a deciding run of the arm's margin file at 2 partitions, whose `margin` the harness's own ladder writes over made reads of each rung's window, five rungs ending `behind`, each with its made trace in `testdata/artifacts/`, which `TestTheFanoutTableReadsEachCriterionFromItsPhase` and `TestTheFanoutTableReadsEachMarginRung` edit for each case and hold equal to the committed files; every made phase and rung holds a hot recipient but the read-once arm's `one-times` phase, whose is `null`.
`testdata/fanout-table/<Job>/` holds each arm's short Job record as its run stored it, its `results.json` gzipped as `results.json.gz` beside its trace in `artifacts/`; `TestTheFanoutTableReadsEachCriterionFromItsPhase` holds each to `results-v1.schema.json` and reads its one-times phase alone, with no ten-times reading, and its full-store phase apart.

`loadgen envoy-judge fanout-table -select <verdicts.json>` writes an arm's selection from a JSON object of each partition count read so far and whether it passes the marks the run applies (`SelectFanoutCount`): the first passing count of the bracket 1, 2, 4, 8, 16 and 32; where none passes, the steps 40, 48, 56, 64, 80, 96, 112 and 128 in turn, stopping at the first passing one; then every integer between the last failing count and the first passing one, the lowest passing selected; where 128 still fails, `no_tested_count_up_to_128_passes`.
It names the counts the rule asks for next, and selects no count above `FANOUT_MAX_PARTITIONS`, 256, whatever verdict one holds.

## The event catalogue

Each name between the two markers below is an event, a planted fault or a drive event of side A.
Each has a maker in `events.go`, `faults.go`, `drives.go`, `native_fill.go` or `native_margin.go`, and a record field in `testdata/results-v1.schema.json`: `events.<name>`, `faults.<name>` or `drives.<name>`.
`TestEveryEventOfTheCatalogueHasAMakerAndARecord` reads the names between the markers, and side B's catalogue between the same markers in `COUNTERS.md` where that file is present.
An event names the evidence outside the program under test that shows it happened; side B's relay-record comparison adds the records each event must cause.

<!-- envoyload:catalogue:begin -->

| Name | Kind | Parameters | What the driver does | Evidence outside the program | Record |
| --- | --- | --- | --- | --- | --- |
| `register` | event | `sessions` | Registers that many new sessions, each at its assigned replica (`POST /v1/interests/subscribe`). | each registration's answer, with the listener that gave it and its `gap` | `events.register` |
| `clean_stop` | event | `sessions` | Stops that many sessions as a client's stop does: each hands back its roles, deletes its session (`DELETE /v1/sessions/<id>`) and closes its connection. | each delete's answer | `events.clean_stop` |
| `new_delivery_epoch` | event | `sessions` | Stops each of that many sessions as `clean_stop` does, then starts it again with a new delivery epoch and client instance. | each registration's answer | `events.new_delivery_epoch` |
| `reconnect` | event | `sessions` | Each of that many sessions closes its connection and registers again with the same listener. | each registration's answer; frames each session reads while assigned to the same listener, with their reply subjects | `events.reconnect` |
| `reconnect_all` | event | none | Every session closes its connection at once and registers with the next replica in a fixed order. | each registration's answer; frames each session reads while assigned to its new listener, with their reply subjects | `events.reconnect_all` |
| `slow_recipients` | event | `share` | That share of sessions answers one receipt each 10 seconds. | the transcripts | `events.slow_recipients` |
| `absent_recipients` | event | `share` | That share of sessions stops answering; from then on each counts as intentionally absent. | the transcripts | `events.absent_recipients` |
| `kill_delivering_replica` | event | `machine_id`, `messages_after_move` | Runs the hooks registered before a kill, then sends `SIGKILL` to that replica's process, which does not start again in the run. Each of its sessions registers with a surviving replica, and the driver stores `messages_after_move` messages to the moved sessions after the move. | the process's Wait result; registration answers at the survivors; frames each moved session reads while assigned to a survivor, with their reply subjects | `events.kill_delivering_replica` |
| `rolling_restart` | event | `machine_id`, `new_instance_id`, `messages_after_move` | Starts the generation `new_instance_id` with the replica's machine id, its own address and inbox prefix while the old process runs and holds the machine's binding, and waits until it answers on `/v1`. Runs the hooks registered before a `SIGTERM`, sends the old process `SIGTERM`, and moves the replica's sessions to the new address at their next registration. Waits for each moved session's registration answer within the settle bound, then stores `messages_after_move` messages to the moved sessions and records their delivery. It never waits for a frame before storing those messages. | both processes' starts and Wait results; the new process's `/v1` answer; registration answers; frames each moved session reads while assigned to the new generation, with their reply subjects | `events.rolling_restart` |
| `kill_nats_server` | event | `server`, `down_for` | Kills that server's `nats-server` through its node supervisor and starts it again after `down_for`. Refused for `observer_server`. | the supervisor's kill and start; the first publish the stream accepts after the kill | `events.kill_nats_server` |
| `fill_mailboxes` | event | `hold`, `drain_bound` | A native run's alone ("The full-store phase"): lowers ENVOY_MAILBOXES' `max_bytes` to its stored bytes, stores a burst of at least 4 × `Batch` sources for each partition while it is full, raises the limit back after `hold`, and drains until every committed checkpoint passes the last source or `drain_bound`. | both streams' `STREAM.INFO` with `deleted_details` before and after; each edit's answer; the committed checkpoints at `envoy_fanout`'s leader; the replicas' traced deletes | `events.fill_mailboxes` |
| `raise_partition` | event | `rung`, `window`, `ceiling` (29), `drain_bound` | A native run's alone ("The native run files"): climbs a ladder of rungs unbroken, within its phase's one step, rung 0 the load alone and rung k adding sources that reach partition 0 alone at o × 1.25^k copies a second; ends after the first rung whose partition 0 stores under 90% of what it was offered, one that offers under 95% of its intended rate, or rung `ceiling`, drains until partition 0's committed checkpoint passes the last source or `drain_bound`, and reads the whole ladder's correctness once after the drain. | the publication log's copies offered each partition in each rung's window; ENVOY_MAILBOXES' copies stored there, read at its leader; the committed checkpoints at `envoy_fanout`'s leader | `events.raise_partition` |
| `revoke_credential` | event | `sessions` | Revokes the credential of each of that many sessions: the broker stand-in answers its token as revoked, and a reload of the NATS authorization drops its user's grant. | the reload's answer; the stand-in's answers; each path's last message in the session's transcript | `events.revoke_credential` |
| `nojs_requests` | event | `share` | Sends JetStream API requests from `NOJS` as `harness-nojs`, at that share of the step's calls. Needs `audit.nojs: true`. | the `NOJS` advisories on the audit connections | `events.nojs_requests` |
| `run_end_stop` | event | none; never in a run file | The driver's own end of every run ("Finalization"): after the workload cut, `SIGTERM` to every listener still running. | each listener's Wait result and both output EOFs | `events.run_end_stop` |
| `drop_after_storage` | fault | `every` (100) | From before the first measured delivery to after the comparison cut, the session driver rejects each `every`-th distinct stored message and recipient pair (session, stream id, stream sequence) at its admission point, before the recipient records, tracks a gap for or answers the frame, and rejects that pair's every retry too. Connection probes, frames that carry no stream sequence, an absent session's frames and the other pairs pass unchanged. | the measured window's lost deliveries in the storage-to-receipt counts (`lost`, and `lost_share` of the delivered and lost), beside the rejected frames the driver logged apart from the transcripts (`dropped` distinct pairs, `rejected_attempts` with retries), and each set's identities in the record's evidence (`lost_deliveries`, `rejected_frames`); a window with no loss fails | `faults.drop_after_storage` |
| `count_at_send` | fault | `absent_share` (0.1) | Needs every live listener to run a build with `tags: [envoyharnessfault]`, whose `cmd/listener/fault_count_at_send.go` counts a frame `received` where the relay counts it sent; the tag is compiled in, so the fault lasts the listener's whole process. That share of recipients is absent from before the first measured delivery to after the comparison cut. | each listener's raw `/metrics` delivered count read before the clock and again just before the comparison cut, each body stored as an object, against the distinct receipts in the transcripts of the frames that listener sent whose answers lie between its two reads: each delivery answered `received` or `done` counts once, as the listener counts it, and a `progress`, a `nak`, a silent frame or an answer that did not go out counts none; the counts and receipts summed over the listeners give `excess` | `faults.count_at_send` |
| `lost_publish_answer` | fault | none | At the measured window's start, a running session that reads its frames sends one marked message to another through an answer hop on its own path to its listener (`fault_hop.go`), with its own listener client's bearer and HTTP client. The hop serves on 127.0.0.1, forwards the request whole, waits for the listener's whole answer and records its status, then closes the sender's connection without writing a byte: the listener answered, and the sender gets no answer. It never cancels the forwarded request before its answer. It is no lost NATS publish acknowledgement. | the three sides; `listener_status`, the hop's record of the listener's answer, apart from them; shown where the sender's outcome is `unknown` and a committed effect is present | `faults.lost_publish_answer` |
| `paused_former_holder` | fault | none | At the measured window's start, pauses the holder of the step's first role with a communication pause, not an OS process suspension: its connection closes and its registrations and frame reads stop, with no deregistration, its session epoch, client instance, roles and resume point kept. A third session publishes 3 marked role messages; another session claims the role with the listener's hard claim, last claim wins, the fault's recorded act (`claim`); the third publishes 3 more; then the former holder resumes with its retained identity. | the three sides, the transcripts holding every receipt and duplicate after the resume; `former_holder` and `current_holder`, read from the role claim store (`envoy_roles`) before and after the act; `former_holder_paused`, whether the driver held the former holder disconnected when the claim landed, and `pause`; shown where it was paused, the two holders differ and a committed effect is present | `faults.paused_former_holder` |
| `role_transfer_unread_mail` | fault | none | At the measured window's start, the holder of the step's first role stays connected and registered but reads nothing (an absent answer policy) while a third session publishes 3 marked role messages to it. Another session then claims the role with the listener's hard claim, the fault's recorded act (`claim`), and the listener copies the former holder's unread role messages to the role's kept lane (`cmd/listener/role_takeover.go`); then the former holder's answer policy is restored. | the three sides, the committed effects with each kept-lane copy of a marked message; `unread_before`, the marked messages above the acknowledgement floor of the former holder's session consumer, read from that consumer before the claim; `former_holder` and `current_holder` as for `paused_former_holder`; shown where `unread_before` is above 0, the two holders differ and a committed effect is present | `faults.role_transfer_unread_mail` |
| `expired_or_restored_stream` | fault | none | At the measured window's start, disconnects a running session that reads its frames as `paused_former_holder` pauses its holder, and another session sends it 3 marked messages. 20 seconds later (`faultExpiryWait`) it lowers the notification stream's MaxAge to 10 seconds (`faultExpiryAge`) with a stream update of the configuration it read, the duplicate window lowered with it where longer, since the server refuses a window longer than MaxAge, and nothing else changed. The server removes every message older than 10 seconds across the whole stream at once, and keeps removing them until the listener's keeper puts the deployment's settings back, within one keeper period (30 seconds): so the fault removes only what has gone unread for 10 seconds, its own messages and any other delivery that old. It reads the stream again, then reconnects the session. No backup or restore. | the three sides; `removal_observed`, the marked sequences gone and the stream's first sequence moved, read right after the update; `gap_observed` and `gap_notices`, the session's gap notices since the act, from its registration answers and frames at the comparison cut; `max_age_restored`, MaxAge read after the settle until it is back at its value before the act, for up to two keeper periods, and recorded as read; shown where the removal and the gap are both observed | `faults.expired_or_restored_stream` |
| `interest_registration` | drive | `topics`, `total_bytes` | Registers one session of its own, with a client instance of its own, with that many topics of that total size, then sends its heartbeat, then removes its interest record, an unsubscribe of all its topics, so the chunk reaper collects its chunks. That is the drive's interest removal, no session end. | reads `interest_keys_after_register`, `interest_keys_after_heartbeat` and `interest_keys_after_deregister` (after the interest removal): the listener's interest-store keys after each | `drives.interest_registration` |
| `held_first_delivery_mention` | drive | none | Holds the first delivery of an issue's event to one session while Dispatch stores a mention of the same issue for that session. | reads `held_delivery` and `stored_mention` | `drives.held_first_delivery_mention` |
| `role_holder_kill` | drive | none | Kills a role's holder. | reads `deliveries_to_next_holder` | `drives.role_holder_kill` |
| `takeover_stalled_handback` | drive | knob `handback_proxy` | Forces a take-over of a hold while the hand-back's bytes stay in the client's own kernel send queue, behind `internal/stallrelay`, a proxy that stops reading the client's socket. | reads `deliveries`, `naks` and `client_send_queue` (the client socket's `tx_queue` from `/proc/net/tcp` in the driver container) | `drives.takeover_stalled_handback` |
| `role_lane_refused_revoked` | drive | none | Refuses a role lane, then revokes it. | reads `self_health_probe` and `rebind`: the listener's lines of each | `drives.role_lane_refused_revoked` |
| `two_failed_requests` | drive | none | Makes two requests on different subjects fail at the same time. | reads `answers`: each request's answer | `drives.two_failed_requests` |
| `resend_in_process` | drive | none | Resends a team publish and a captured publish while the first of each is in process. | reads `answers` and `in_process_lines` | `drives.resend_in_process` |
| `webhook_replay_in_process` | drive | none | Replays a webhook delivery while its first publish is in process. | reads `answers` and `in_process_lines` | `drives.webhook_replay_in_process` |
| `undecodable_role_envelope` | drive | none | Publishes directly to a session subject a role frame whose role a read can tell but whose envelope the listener's decode refuses (an event id written as a number). | reads `session_copies` and `kept_lane_copy` | `drives.undecodable_role_envelope` |
| `unreadable_role_frame_kept` | drive | none | Publishes to the role's kept lane `notifications.envoy.kept.role.<role>` a frame whose role no read can tell. | reads `kept_lane_error_line`: the kept-lane walk's ERROR line `listener kept role message cannot be decoded` with the error it names | `drives.unreadable_role_frame_kept` |

<!-- envoyload:catalogue:end -->

A drive event runs at whatever build its run names, so the work that runs the drives can run each at its fix's build and at that build's first parent.
A drive's parse is checked against a real run's lines only through `testdata/captured/logs/<drive>.txt`, the lines of the drive's first run at its fix's build, which that run's native proof Job captures.
No such file is committed, so no drive's parse of a real run's lines has been checked; `TestEachDriveParsesItsCapturedLogLines` checks each parse against lines written in each program's own format.
A store fault's record compares three observations of it, each with its own source and its own read time: `sender_status`, the sender's own call outcomes (`accepted` for a 2xx answer, `refused` for another answer, `unknown` for none, and `mixed` where its sends differ), at its last send's return; `recipient_transcript`, one effect, the stored message's event id, for each distinct session and stream sequence receipt of the fault's messages in the transcripts at the comparison cut, so a second session's copy is a second effect; and `committed_effect`, each of the fault's messages read again from the stream by its sequence after the settle, with the kept-lane copies of a role fault's messages.
Each fault marks its messages with a text of its own, and its act takes them by that text among those stored after the stream's last sequence before its first send.
A message gone from the stream is an empty observation; an observation that is absent, failed or unreadable is no evidence and fails the fault.
`agree` is an observation, false or duplicate effects included, and fails nothing; a fault run whose record does not show its fault, or whose observations are missing, fails its check.
A store fault's acts run in the schedule's action loop beside the profile's own operations and never wait: a wait is an act at a later offset, so a phase whose schedule ends before its fault's last act is refused.

A `drop_after_storage` record's evidence holds two sets of identities from two sources, neither read from the other.
`rejected_frames` is the session driver's log of each frame its admission filter rejected up to the comparison cut, kept apart from the transcripts, each retry an entry of its own: the session, stream id, stream sequence, `delivered` and reply subject; the `subject` and `stored_at` the frame's `Envoy-Subject` and `Envoy-Stored-At` headers carried, `stored_at` left out where the frame carried none it could read; and `at`, when the driver rejected it.
`lost_deliveries` is each delivery the step's own storage-to-receipt count of the measured window found lost, handed over by that count as it counts it: the session, and the stored message's `stream_seq`, `subject` and `stored_at` from the harness's ordered consumer, whose record holds no stream id, so neither does the entry; the step's phase record holds the same entries ("R3: counts, times and reads").
`lost` is the number of `lost_deliveries` and `dropped` the number of distinct rejected pairs; a `lost` equal to `dropped` proves no set equality, since a rejected pair stored outside the measured window is no lost delivery and a delivery lost for another reason is no rejected pair.
A reader matches the two sets by session and stream sequence, within the stream the rejected frames' stream id names, and so finds the pairs in both, the lost deliveries no rejected pair explains, and the rejected pairs stored before `measured_from`, or at or after `workload_stopped_at`, that the window does not count.
Neither entry changes `lost_share`, `fault_seen` or the outcome.

An event's `evidence` entries hold JSON in `detail` for these four `kind` values:

| Kind | Records in `detail` |
| --- | --- |
| `registration_transcripts` | Registration answers of the sessions the event acts on; for a replica move, only the moved sessions. |
| `recipient_transcripts` | Frames of those same sessions. |
| `moved_registration_transcripts` | Registration answers of the moved sessions, captured after the move's registration wait. |
| `post_move_recipient_transcripts` | Frames of the moved sessions, captured after the post-move delivery wait. |

Each field is scoped by session, from the step's record-period start through that evidence entry's capture time, not from the event's start.
The move fields include the moved sessions' pre-move records as well as their records at the new listener; `post_move` describes when evidence is captured, not a time filter.
`reconnect_all` acts on every session, so its transcript evidence includes every session.
The phase's whole transcripts remain the source for whole-population comparisons.

Each frame record keeps two observations apart: `ListenerInstance`, the listener the harness assigned the session to when the frame came, and `ReplySubject`, the reply subject the frame carried, with `ReplyInbox`, that subject without its last token.
The harness reads no listener or process from the reply subject, and the assignment does not show which process sent the frame.
A non-edge listener puts the reply subjects of its relay frames and connection probes under a fresh `_INBOX.` inbox, apart from its generation's `inbox_prefix` (`sessionReplyInbox` in `cmd/listener/session_relay.go`).
An edge listener puts them under its machine's receipt family.
API requests are still attributed to a generation by its `inbox_prefix`, but relay frames and connection probes are not.

The kill and the rolling restart run the hooks registered before a kill and before a `SIGTERM`.
Side A registers none; side B's kill fence scrapes the victim and snapshots its taps there.

Each event's maker that `RunEvent` calls runs inside the event bracket hooks (`RegisterEventBracketHook` in `events.go`): each event and drive event of a step, and the driver's `run_end_stop`.
A planted fault's own use of a maker (`count_at_send`'s `absent_recipients` when it arms) runs no bracket hook.
The registered hooks run in registration order, the first outermost, around the hooks of the event's context (`EventContext.BracketHooks`).
In a load run each step's context takes the hooks of the run's runtime options (`WorkloadRuntimeOptions.EventBracketHooks`, which a test sets, and which no other run sees); a hook there with no function is refused before the run starts.
A hook, and an event's maker, controls the run's probe through `EventContext.Probe`, nil where the run names no probe ("The probe").
A hook takes a reading, calls `run`, which runs the maker, takes another reading once `run` returns, and adds both to the record `run` answered (`EventContext.AddEvidence`).
A reading taken before `run` keeps its own time when the hook adds it to a record of its own and appends that record's evidence to the one `run` answered.
The maker's error and its partial evidence stay in the record, and an error of the hook's own is joined to the maker's and fails the event.
`run` runs the maker once: a second call runs nothing and answers an error.
A hook that returns without calling `run` fails the event, whose error says the maker never ran, and so does one that returns a record other than the one `run` answered.
A run with no bracket hook calls each maker alone.
Side A registers none; side B's stream reader takes its readings of the stream there.

## Setup hooks

A setup hook is a step another side adds to a load run's setup (`RegisterSetupHook` in `workload.go`), such as side B's `plant_gap`.
Each registered hook runs once in each load run, in registration order, which is Go's init order, followed by each hook of the run's runtime options (`WorkloadRuntimeOptions.SetupHooks`, which a test sets).
The hooks run as one step, once the first generation of each listener and of Dispatch is ready, and before the route probe, the probe's start, the rule evaluator's start, Dispatch's seed and the start of any session.
So a message a hook stores comes before every message the rest of the run stores on the notification stream, but after the wake report (`listener_ready`) each listener stores on `notifications.legion.wake` as it starts.
A hook gets the run file as the driver applies it, the harness's own JetStream client and its admin connection, and `AddEvidence`, which adds evidence to the hook's entry of the record (`SetupContext`).
Since every registered hook runs in every load run, a hook reads the run file to decide whether this run needs it, and returns at once where it does not; its entry still records that it ran.
Each hook that ran has one entry in the record's `setup`: its `name`, `started_at`, `ended_at`, `evidence` and `error`, null where it passed.
A hook's error ends the run there, with a workload failure that names the hook (`setup hook <name>: ...`), and no later step runs; `setup` still holds that hook's entry.
A run with no setup hook has no `setup` in its record.
No two hooks of a run share a name: a registration of a taken name panics, and runtime options that add one are refused before the run starts.

## Session identity sources

A session identity source is what another side adds to reserve the sessions its makers start during a load run (`RegisterSessionIdentitySource` in `workload.go`), beyond the schedule's (`load-session-<n>`), the `register` events' (`load-event-<n>`) and the probe's (`probe-<instance_id>`).
A source is a function of the run file as the driver applies it (`EffectiveRun`) that answers how many session ids it reserves under each prefix.
Each registered source is asked once in each load run, in registration order, which is Go's init order, before the run writes its NATS authorization, and so before NATS, the broker stand-in or any program starts (`prepareCluster`).
A reserved id is its prefix, a hyphen and its number, from 1 to the prefix's count, in eight digits or more (`<prefix>-00000001`), as the `register` events' ids are, so a run's reserved ids follow from its sources' counts alone.
Each reserved id has a NATS user of its own with the grant every simulated session has (`NewSessionUser`, `natsgrant.Session`), so no measured phase reloads the authorization to admit a session.
A run whose sources reserve nothing has the users of a run with no source.

The run fails before it writes its authorization, with an error that names the source, where:

- a source answers an error;

- a prefix cannot begin a session id: it is empty, is no single subject token (`natsgrant.SessionToken`) or names no session consumer (`bus.SessionConsumerName`);

- a count is below 0;

- two sources reserve one prefix;

- a reserved id is one the schedule, a `register` event or the probe names already.

The workload's pool (`loadWorkload.sessionIdentities`) gives each reserved id to one session start alone: a maker takes the next id of its prefix (`next`), in order from 1, for each logical session it starts.
That session's own reconnect, move or resume keeps its id and its user, and takes no other id.
A prefix no source reserved, and one whose ids are all given, answer an error that names the prefix, so the maker's event fails before the session registers.
An id no maker takes is never registered.
A session connects only as its own user (`connectSession`), and an id with no user is refused at its connect: the run has no other user, reload or wider grant to fall back on.

## The observer driver handle

A load run hands each observer its driver in `Prepare` (`ObserverContext.Driver`, a `*LoadDriver`; nil for every other executor).
An observer registers a hook at a moment with `On(moment, hook)`; a hook is `func(ctx context.Context, v *DriverView) error`.
A moment that is none of the six, or a nil hook, fails the observer's `Prepare`, naming why, and the attempt ends `failed` before any build.
A hook registered outside `Prepare` is refused, and the run fails at its next moment, or at its end, naming the refusal.

An observer of a `gauge_binding_expiry` run may also interpose in its listeners' NATS path, once, in its `Prepare`: `InterposeListenerNATS(f)`, where f is a `ListenerNATSInterposer`, `func(ctx context.Context, g DriverGeneration, natsURL string) (string, error)`.
Before the run starts each listener generation, the first and every later one, it calls f with the generation, whose process has not started (no start and no spool), and one NATS URL that carries the generation's user and password at the run's observer server, which no event stops; the generation starts with f's answer, one NATS URL that carries those credentials, such as a relay's, as its `NATS_URLS` and `ENVOY_NATS_URLS`, and its row of the program map names that answer, its user and password left out (`interposed_nats_url`).
A generation whose f fails, or answers no NATS URL with a host, is not started, and the run fails, naming the generation.
A second interposition, a nil f, and one in a run of any other variant fail the observer's `Prepare`, naming why; one registered outside `Prepare` is refused as a late hook is.
Every other run starts its listeners with the run's servers as their NATS addresses.

The moments, in the order a run reaches them:

| Moment | When |
| --- | --- |
| `servers_serve` | The NATS servers serve, and the notification stream and the buckets a listener copies are made; the broker stand-in, Postgres and the audit's quiet point have started, so the audit counts every request an observer makes from here on; no program generation has started. |
| `first_generations_ready` | The first generation of each listener and of Dispatch is ready, the setup hooks and the route probe ran, and the probe's first generation is ready; before the rule evaluator's start, which reads the generations' `/metrics`, Dispatch's seed and any session. |
| `phase_start` | At each phase's start, once for each phase, before its first step stops or starts a session or offers load; the view names the phase. |
| `producers_stopped` | The last phase's last step's schedule ended, which stops its producers, and that step settled. |
| `before_end_stop` | Every program generation, the rule evaluator and the run's sessions still run. The driver records the workload cut once these hooks return, then ends the sessions, stops the evaluator and makes `run_end_stop` ("Finalization"). |
| `programs_stopped` | Every measured program has its Wait result, output EOFs and spool flush, including after a workload error. NATS and the observer connections still run; those connections close after the hooks. |

Hooks run on the run's own goroutine, so the run waits for each: in the run's observer order, then each observer's registration order, each with a view of its own.
A normal moment stops at its first hook error, with a `workload` failure naming the observer and moment.
At `programs_stopped`, every hook runs despite earlier errors; the joined errors still make the evidence incomplete.
Normal moments with hooks write `driver_hooks` lines ("Event parts").
The shutdown moment writes `artifacts/driver-programs-stopped.json`, referenced in `execution.artifacts`, because the recorder already refuses ordinary event writes during finalization.
A hook may keep its view and call it from goroutines of its own until the run ends; each read answers a copy that shares nothing the run changes.
Apart from the settle, registration pause, listener NATS interposition, reader-case parts and operation clients described here, nothing the view gives changes the run's offered load, events or faults.

The view (`DriverView`) gives:

- **The cluster as the observer sees it**: `ObserverConn`, the observer connection, as `harness-observer` to the run's servers with inbox prefix `_OBSERVER`, opened at the first call and closed after `programs_stopped`, before the audit's drain; `ObserverIdentity`, its user, account, inbox prefix and connection name; `Servers`; every page of a server's `/connz?subs=1&auth=true` through `Connz`; and `Varz`.
  `HarnessIdentities` also lists the admin requester (`harness-admin`, `_INBOX.harness-admin`) and the short-lived census reader (`harness`, `_INBOX.harness`), without credentials, before any measured generation starts.
  Their explicit prefixes identify their requests even after their connections close.
  The observer user subscribes `$JS.API.>`, `$JS.ACK.>`, `$JS.EVENT.ADVISORY.CONSUMER.>`, each generation's `<inbox_prefix>.>` and each operation user's (`_OPERATION.<instance_id>.>`), and `_OBSERVER.>`, and publishes nothing but JetStream API reads (account, stream and consumer info, names and lists, and stored-message gets): the servers refuse it any other publish or subscription.
  The audit's known clients file its connection as the observer's, and each step's tally names its advisories apart ("The API audit record").
- **Each NATS server's log** (`ServerLogs`): each server's name, its log file (envoy-node's `-log`, `<work dir>/out/<name>.log` in the Job) and the log as the server wrote it up to the read, in whole lines, a line still being written left out; the run stops no server, so a read works through the finalization.
- **The generations** (`Generations`): each program generation whose process runs, with its address, inbox prefix, NATS user and start, and its process's output spool (`Spool`), as the probe's generations give theirs, whose stdout and stderr `ProcessSpool.Snapshot` reads while the process runs; and `Metrics`, the raw body of a running generation's `/metrics`, read now and whole: an answer other than 200, an empty body or a body cut short is an error.
  Each generation of the listener's observation build (`tags: [envoy_observation_test]`) gets `ENVOY_OBSERVATION_ADDR=127.0.0.1:0`, so it binds its control on a free loopback port and names it in its log line `observation control listening`, field `addr` (`cmd/listener/observation_hooks_control.go`), which its spool reads; no other listener gets that setting, and a run of `core` alone sets it on none.
- **The operation clients** (`OperationClient`), in a run whose checks hold `h-v-traffic` and whose listener build is the observation build: for a running listener generation, what its control route `POST /test/jsapi` takes to open its second client (`action: open`, which calls `bus.NewAPIObservationClient(url, prefix, seed, bank)`): `URL`, the run's observer server with the generation's operation user and its password; `Seed`, empty, since that user signs in with the password the URL carries; `InboxPrefix`, `_OPERATION.<instance_id>`; and `NATSUser`, `<nats_user>-operation`, by which `/connz` (`authorized_user`) and the generation's row of the program map (`operation_client`) name the connection.
  The user holds the generation's own grant, so its connection and its requests are the generation's, under the listener's caller ("Programs and their identities"); every other run declares no such user, and the call fails there, as it does for a generation whose process does not run.
  `OperationIdentities` gives a detached map from every prepared listener instance, future generations included, to its operation client's `NATSUser` and `InboxPrefix`, without credentials, before any generation starts.
- **The settle** (`Settle`): the last step's settle, once its producers stopped: the phase and step, when the producers stopped, the fence the settle read the stream to, when the deliveries settled, the live work then (the step's deliveries from storage to receipt, each outstanding one and the intentionally absent sessions, kept apart), its consumer read, and its read of the census bucket's committed record (`census/frontier`) as `harness`.
  Called earlier from an observer's goroutine, it waits for the settle; reading it stops nothing.
- **The registration pause** (`PauseRegistrations`): stops new registration requests and returns after every in-flight request is recorded, with an idempotent resume function.
  It fails when the run has no session driver.
  Use it only for a finite scrape after the producers stop, and resume before stopping, moving, closing, disconnecting or waiting on registration-producing work: a registration waiting for the pause cannot be cancelled.
- **The stored stream** (`StoredThrough`): every message the run's own ordered consumer of the notification stream recorded (`OfferedTracker`), in stream order, once it has recorded the stream through the sequence asked for, a copy; it fails where its context ends first, and a call after the run ended, when the consumer records nothing more, waits for a sequence past the last it recorded until then.
- **The record so far** (`Record`): the frames and registrations of the current step, the running sessions, the program map with each start and end, the process samples, the events, faults and drives of the steps that ended, the consumer reads and the last one, the phases, the rule evaluator's section with its intervals, and the series each generation of a baseline build served at the evaluator's start.
  It also holds each relay frame a simulated session's own subscription on its relay subject received since the first step began (`Arrivals`), kept on arrival before the session's answer policy, the admission filter or an absent session's drop applies: the session, when the frame arrived, and its subject, stream id, stream sequence, delivered count, stored time and gap.
  Connection probes are not frames, and a session whose connection the driver closed holds no subscription, so a frame sent to it is in none.
  Only a run that selects an observer other than `core` keeps them; the observer user holds no subscription on the relay subjects, since the send route reads a relay subject no subscription holds as a stopped session.
  The record also holds the session driver's whole-run `Ledger` (`DriverLedger`): each session, its plugin and plugin version, each listener span from an accepted registration until its next accepted registration at another listener or a confirmed `deleted:true`, and each role span until its accepted hand-back, confirmed delete or another session's accepted claim.
  Its `Registrations` and `Stops` retain every request across phase-record resets.
  Each registration records `RequestRecorded`, `SentAt`, `Plugin`, `PluginVersion`, `ClientInstanceID` and `ResumePresent` from the actual request, with its answer time and status, and a keep-alive also `KeepAlive` and `KeepAliveLagMS` ("The session driver").
  A cancelled request whose admission is unknown stays recorded with status 0.
  And it holds each send to a role the run made, in the order sent (`RoleSends`, each a `DriverRoleSend`): the role, the path `publish` (a publish to `notifications.role.<role>`, the one route by which the run sends to a role), the caller class and caller as `cmd/listener/census_series.go` classes the credential (`shared_token` for the run's bearer, with the source session the request names), the listener generation that answered, when, and the answer's status.
  And it holds each gap of the sessions' own NATS connections since the first step began (`ConnectionGaps`, JSON `connection_gaps`, each a `ConnectionGap` as `$defs.connection_gap` of `testdata/results-v1.schema.json` names it), as each connection's own nats.go handlers report it, through wrappers that still call every handler the workload's connect set: each slow consumer with its session, its subscription's subject and its time, and each disconnect, with its error (none for a close, the driver's own among them), and reconnect, with its session and time; nats.go reports a subscription's slow consumer once until it catches up, so the record also gives each open relay subscription's dropped messages, read when the record is read (`SubscriptionDrops`, JSON `subscription_drops`, each a `SubscriptionDrop`, `$defs.subscription_drop`).
  A run with none gives empty lists; a closed subscription, whose count its client no longer reads, is left out of the drops.
  After the workload cut, until the last finalizer returns, its frames, registrations, sessions and arrivals are those the run's sessions held when the run abandoned them.
- **The probe** (`Probe`, the run's `ProbeControl` with each generation's start, nil where the run names none) and `LastScrapes`, the rule evaluator's `lastScrape` of each generation, read now from Prometheus's `/api/v1/targets`.
- **The run's own results folder** (`ResultsFolder`): a reader of `results/<results_folder>/envoy-harness/` of the bucket the attempt writes to, which lists the folder's runs and reads a run's newest attempt, the one `ReadAttemptState` finds, with its `results.json` and `artifacts/api-proof.tgz`, each with the generation the bucket lists, its size and its SHA-256.
  It has no write and no delete, and it refuses any name outside that folder.
  A run with no attempt, and a newest attempt with no `results.json` (running, failed or killed), are an error that wraps `ErrNoResults`, which `errors.Is` tells from a read that failed.
- **The reader cases' driver-held parts** (`ReaderCases`), only in a run whose check's manifest names a reader case (COUNTERS.md, "The reader cases": the clauses `recipients.eligibility`, `recipients.record-loss`, `recipients.full-erasure`, `recipients.baseline-clock`, `traffic.binding-gauges` and `traffic.binding-freshness`), and nil in every other run.
  They act on the run, from a hook at `producers_stopped` or `before_end_stop`, or after `Profile` returns: the replica controller; the run file's next generation of a listener; a normal registration and a role claim through a listener generation's `/v1`; `Profile`, which waits until every phase's producers stopped and the last step settled; `DeliverRole`, which publishes a marked message to a role through a listener generation and waits until the role's holder among the run's sessions reads a frame of it from that generation's own connection; and `RecreateDurable`, which deletes a machine's binding durable as `harness-admin` and makes it again with its configuration.
  In a run of a census case variant (`census_eligibility`, `census_record_loss`, `census_full_erasure`, `census_same_sequence`) they also give `HarnessConn`, the run's own harness connection as `harness-admin` to the observer server, the one `SetupContext.Conn` gives a setup hook, for a case's reads and changes of the notification stream, the census bucket and its durable, the interest bucket and its private test stream, from a hook at `producers_stopped` or `before_end_stop`; it is nil in every other run, and a case never closes it.
- **The records only an observed run writes**: each phase record's `offered_labels`, the values the step offered of each label of the listener's that a series keeps whole, from the step's start until its record, as the listener labels them: `plugin` and `plugin_version` of `envoy_registrations_total` and `envoy_live_sessions`, of each registration the run sent (trimmed, `""` included); `route`, `event` and `hook` of `envoy_webhook_deliveries_total`, of each webhook delivery, a profile's or the corpus replay's (GitHub's `X-GitHub-Event` and `X-GitHub-Hook-ID`, a Slack event's kind and `none`); `source` and `topic_prefix` (`metrics.TopicPrefix`) of `envoy_messages_received_total`, of each message the stream stored that a listener decodes and counts, a forward copy left out; `path` of `envoy_listener_requests_total`, the listener's route pattern of each `/v1` request the run sent a listener; `path` of `envoy_webhook_body_refused_total`, of each webhook delivery, any of which the body budget can refuse; and `machine` of `envoy_listener_start_time_seconds`, of each listener generation that ran in the step.
  And `served_series` of each listener build from a commit: each line of `packages/envoy/cmd/listener/testdata/served-series.txt` as the build's worktree held it, read before the builder removed the worktree; a build record has no `served_series` for another program, a build by digest or a commit with no such file.
  A run of `core` alone writes neither, so its phase and build records keep their shape.

An observer's finalizer gets the recorded workload cut and a copy of the load sections (`FinalizationInput.WorkloadCutAt` and `Load`), and may set the record's `comparison` (`FinalizerResult.Comparison`, "Other parts of the record").

The focused checks of the listener's observation address and operation clients start actual listener binaries through this driver, not a shell listener:

```sh
go test -count=1 -parallel=1 -timeout=5m \
  -run '^(TestOnlyAnObservedRunGivesTheListenersObservationBuildItsControlAddress|TestEachListenerGenerationOfAnObservedTrafficRunHasAnOperationClient)$' \
  ./loadtest/envoyload
```

Run them from `packages/envoy`; the fixture builds the child with its observation tag, while the outer test needs none.
This line omits INFRA-8500's listener ("The native run files"), so its listener has no observation build, and the checks keep the cases that start no control: a normal build in an observed run and the observation build in a run of `core` alone get no `ENVOY_OBSERVATION_ADDR` and log no control address.
A run that declares no operation user names none in its authorization or its program map, and refuses `OperationClient`; a generation's inbox prefix inside `_OPERATION` is refused.

## Side B's makers, checks and comparator

`COUNTERS.md` in this directory holds side B's makers (with their catalogue between the same two markers), its checks (with their table between the same two markers as below), the comparator's rules, the probe and its alerts, and the field contract of the `comparison` object of `results.json`, with its schema `testdata/comparison-v1.schema.json`.
Side B writes both files.
Side A's code names no side B symbol: side B fills side A's registries of observers, makers, setup hooks, session identity sources, event bracket hooks, run-file rules, checks, copy kinds and executors.

## The checks of side A

Each check's runs are committed run files, so a tester runs the same files.
The clause ids are those of `clauses.go`, which lists every clause of every check before any handler registers; a record without a verdict for a required clause is incomplete and never passes.
`TestEveryCheckHasItsRunFilesAndControls` reads the three tables between these markers, and side B's in `COUNTERS.md`; together they equal the manifest of `clauses.go`.

<!-- envoyload:checks:begin -->

| Check | Run files | Controls | In the pod |
| --- | --- | --- | --- |
| `h-v-job` | `runs/h-v-job-9c715778.yaml` (10 minutes, the listener by digest at `9c715778`, `before_counters: true`); `runs/h-v-job-head.yaml` (10 minutes, built from the head's commit) | `runs/controls/h-v-job-no-such-digest.yaml` (`variant: invalid_build`, a digest that does not exist: the judge reads `failed.json` and no offered load); `runs/controls/h-v-job-drop-listener-series.yaml` with `controls/h-v-job-drop-listener-series.patch` on the head's listener build, which then serves no `envoy_sessions_without_consumer`; `controls/h-v-job-not-run-from-scrape.patch` in a copy of the harness's checkout, where the evaluator's test of a dropped listener series fails (below) | `git ls-files 'packages/envoy/**/nats-*.tgz'` prints one path; in a copy of the harness's checkout with `controls/h-v-job-not-run-from-scrape.patch` applied, `go test -count=1 -run '^TestTheEvaluatorReportsARuleOfAnOlderBuildAsNotServed$/^a_listener_series_the_head_lacks_makes_its_rule_not_served$' ./loadtest/envoyload/` fails |
| `h-v-profiles` | `runs/h-v-profiles-axes.yaml` (one phase per axis, each 20 minutes after its ramp, with that axis doubled) | `runs/controls/h-v-profiles-coupled.yaml` with `controls/h-v-profiles-coupled-axes.patch` on the harness; `testdata/profiles-missing-axis.yaml` | `go test -run '^TestEveryCommittedProfileVersionHoldsEveryAxis$' ./loadtest/envoyload/`; `go run ./loadtest envoy-profiles compare -version provisional-measure-2026-12-01 -traffic loadtest/envoyload/testdata/traffic-one-axis-25.json`; `go run ./loadtest envoy-profiles show -version provisional-measure-2026-12-01 -scale 10`, then `-scale fanout` and `-scale topics` |
| `h-v-event-faults` (side A's events check; the sibling issue's `h-v-events` holds its clauses with side B's comparisons and controls) | `runs/h-v-events.yaml` (30 minutes, each event of R3 once, the `core` observer alone: `reconnect_all`, `slow_recipients`, `absent_recipients`, `kill_delivering_replica` and `rolling_restart` each with its `messages_after_move`, `kill_nats_server` and `revoke_credential`); `runs/h-v-events-faults.yaml` (10 minutes for `drop_after_storage` and 10 minutes for each of `lost_publish_answer`, `paused_former_holder`, `role_transfer_unread_mail` and `expired_or_restored_stream`); `runs/h-v-events-count-at-send.yaml` (10 minutes, `count_at_send` with `absent_share: 0.1`) | the planted faults: each fault's run names in `expect_fail` the clauses its fault breaks, and the `count_at_send` run must pass with its positive excess | none |
| `h-v-memory` | `runs/h-v-memory.yaml` (the stepped schedule `[1, 2, 4, 6, 8, 10]`, no `audit`) | `runs/controls/h-v-memory-skew.yaml` (`reads_skew: 6s`); `runs/controls/memory-late-response.yaml` (`reads_response_delay: 6s`); `runs/controls/memory-cut-memstats.yaml` with `controls/h-v-memory-cut-memstats.patch` on the harness; `runs/controls/memory-gcsys.yaml` with `controls/h-v-memory-gcsys.patch` on the harness | none |
| `h-v-api-audit` | `runs/h-v-api-audit.yaml` (run after `runs/h-v-memory.yaml`, with the same profile version, seed, builds, programs, reads and step durations, and `audit`) | `runs/controls/audit-tenth-left-out.yaml` with `controls/h-v-api-audit-tenth-left-out.patch`; `runs/controls/audit-busiest-twice.yaml` with `controls/h-v-api-audit-busiest-twice.patch`; `runs/controls/audit-pending-limit.yaml` (`audit_pending_limit`); `runs/controls/audit-skip-readiness.yaml` (`audit_skip_readiness`); `runs/controls/audit-nojs-counted.yaml` (`nojs_requests`, with `controls/h-v-api-audit-nojs-counted.patch`); `runs/controls/audit-nojs-apart.yaml` (`nojs_requests`); `runs/controls/audit-hold-30s.yaml` with `controls/h-v-api-audit-hold-30s.patch`; `runs/controls/audit-close-after-10s.yaml` with `controls/h-v-api-audit-hold-30s.patch` and `controls/h-v-api-audit-close-after-10s.patch`; `runs/controls/audit-hold-3s.yaml` with `controls/h-v-api-audit-hold-3s.patch`; the record `testdata/api-audit-control-record.json` with its copies `testdata/api-audit-control-record-last-20-out.json` and `testdata/api-audit-control-record-timestamps-moved.json` | `go test -run '^TestTheAuditTallyParsesEachCapturedAdvisory$' ./loadtest/envoyload/`; `go test -run '^TestTheAuditRunReadsAtTheQuietPointAndClosesAtTheMarker$' ./loadtest/envoyload/`; `go run ./loadtest envoy-judge -check h-v-api-audit -record loadtest/envoyload/testdata/api-audit-control-record.json`, and the same for each copy |
| `h-v-replay` | `runs/h-v-replay.yaml` (10 minutes, the fixture corpus at a stated rate, with `foreign_secret: 1`) | the `foreign_secret` delivery of the same run | `go run ./loadtest envoy-corpus -out "$TMPDIR/corpus"`, then `envoy-stage corpus` |
| `h-v-drive-events` | `runs/h-v-drive-events.yaml` (each drive event once, at the head); `runs/h-v-drive-22a9041a.yaml` (`interest_registration` at `22a9041abac63b2a8da34a9421dc0d9348a1e92b`, built from its commit) | `runs/controls/h-v-drive-events-unknown.yaml` (an event the catalogue lacks); `runs/controls/h-v-drive-events-reading-proxy.yaml` (`handback_proxy: reading`) | none |
| `h-v-architecture` (no judge: recorded with `dispatch result` from these commands' output, on side A's branch; the sibling issue runs it again on its own) | none | a copy with a file under no note's path | `git diff --name-status <base>...HEAD`, the base being the branch this one stacks on, then `main` once it holds that branch; `yq --front-matter=extract '.paths, .depends_on' .dispatch/architecture/*.md`; `cd packages/envoy && go list -json <each Go package the change adds or changes>`, each import of another component's package compared with `depends_on`; `cd packages/envoy && go run ./cmd/architecture-check ../../.dispatch/architecture` |
| `h-v-production` (the tester's, after the merge) | `runs/h-v-production.yaml`, from the merge commit on `main` | the same run from the merge commit's first parent; a production record with a build identity left out | none |

| Check | Side A's required clause ids |
| --- | --- |
| `h-v-job` | `job.cluster`, `job.replicas`, `job.harness-identity`, `job.target-identity`, `job.not-served`, `job.durable-results`, `job.profile`, `job.chart-once`, `job.invalid-build` |
| `h-v-profiles` | `profiles.axes`, `profiles.burst`, `profiles.question-map`, `profiles.compare`, `profiles.ten-times`, `profiles.recipient-distribution`, `profiles.topic-distribution`, `profiles.stress-fanout`, `profiles.stress-topics`, `profiles.independent-offer` |
| `h-v-event-faults` | `events.counts`, `events.timings`, `events.consumer-reads`, `events.stream-bytes`, `events.kv-rate`, `events.resources`, `events.no-loss`, `events.drop`, `events.count-at-send`, `events.drive-faults` |
| `h-v-events` | `events.counts`, `events.timings`, `events.consumer-reads`, `events.stream-bytes`, `events.kv-rate`, `events.resources`, `events.no-loss`, `events.drop`, `events.count-at-send`, `events.drive-faults` |
| `h-v-memory` | `memory.points`, `memory.complete`, `memory.window`, `memory.heap-default`, `memory.memstats`, `memory.no-audit`, `memory.latencies` |
| `h-v-api-audit` | `audit.same-schedule`, `audit.readiness`, `audit.pinned`, `audit.quiet`, `audit.drain`, `audit.marker`, `audit.dimensions`, `audit.programs`, `audit.no-next`, `audit.step-volume`, `audit.step-total`, `audit.whole-total`, `audit.no-drop`, `audit.cost-reads` |
| `h-v-replay` | `replay.corpus`, `replay.answers`, `replay.rate`, `replay.public-input`, `replay.signature` |
| `h-v-drive-events` | `drives.registration`, `drives.first-delivery`, `drives.role-kill`, `drives.handback`, `drives.refused-role`, `drives.revoked-role`, `drives.failed-requests`, `drives.resends`, `drives.replay-inflight`, `drives.bad-envelope`, `drives.unreadable-role`, `drives.event-exists` |
| `h-v-production` | `production.merge-build`, `production.cluster`, `production.durable-results`, `production.counts`, `production.profile` |

| Control run, copy or input | Expected failing clause ids, or `must_pass` |
| --- | --- |
| `runs/controls/h-v-job-no-such-digest.yaml` | `job.invalid-build` |
| `runs/controls/h-v-job-drop-listener-series.yaml` | `job.not-served` |
| `testdata/profiles-missing-axis.yaml` | `profiles.axes` |
| `runs/controls/h-v-profiles-coupled.yaml` | `profiles.independent-offer` |
| `drop_after_storage` in `runs/h-v-events-faults.yaml` | `events.drop` |
| `runs/h-v-events-count-at-send.yaml` | `must_pass` |
| each store fault in `runs/h-v-events-faults.yaml` | `events.drive-faults` |
| `runs/controls/h-v-memory-skew.yaml` | `memory.window` |
| `runs/controls/memory-late-response.yaml` | `memory.window` |
| `runs/controls/memory-cut-memstats.yaml` | `memory.memstats` |
| `runs/controls/memory-gcsys.yaml` | `memory.memstats` |
| `runs/controls/audit-tenth-left-out.yaml` | `audit.step-total`, `audit.whole-total` |
| `runs/controls/audit-busiest-twice.yaml` | `audit.step-total` |
| `runs/controls/audit-pending-limit.yaml` | `audit.no-drop` |
| `runs/controls/audit-skip-readiness.yaml` | `audit.readiness` |
| `runs/controls/audit-nojs-counted.yaml` | `audit.step-total` |
| `runs/controls/audit-nojs-apart.yaml` | `must_pass` |
| `runs/controls/audit-hold-30s.yaml` | `must_pass` |
| `runs/controls/audit-close-after-10s.yaml` | `audit.whole-total` |
| `runs/controls/audit-hold-3s.yaml` | `must_pass` |
| `testdata/api-audit-control-record.json` and its two copies | `must_pass` |
| the `foreign_secret` delivery of `runs/h-v-replay.yaml` | `replay.signature` |
| `runs/controls/h-v-drive-events-unknown.yaml` | `drives.event-exists` |
| `runs/controls/h-v-drive-events-reading-proxy.yaml` | `drives.handback` |
| a production record with a build identity left out | `production.merge-build` |

<!-- envoyload:checks:end -->

Before a control runs, each leaf clause it must fail is expanded through the manifest's aggregate clauses, and `expect_fail` holds that exact expanded set.
A control whose patch does not apply, or whose build fails, is an infrastructure failure: it never satisfies its expected failure.
Run `git apply --check` on each patch before building its copy.

`h-v-event-faults` is side A's whole events check, judged by side A's judge alone.
The sibling issue's `h-v-events` holds the same ten clauses, verdicts from the same judge, beside side B's receipt, move, bind and excess comparisons; a pass of `h-v-event-faults` is no pass of it.
`events.count-at-send` passes when the planted fault's delivered count exceeds the distinct receipts, from the raw `/metrics` snapshots and the transcripts.
A `count_at_send` read requires a complete raw `/metrics` body.
A refusal, empty body or body-read error fails the fault; a valid partial prefix is never a snapshot.
A build with `before_counters: true` reports each rule whose series it does not serve as `not_served`, which fails nothing (`job.not-served`); for every other build such a rule fails the run.
A build that answers `/metrics` with 404 serves no series, so each rule that reads its series is `not_served`.
A fixed map gives each series of the rules file its program: each `envoy_probe_*` series is the probe's, every other series the listener's.
A rule whose every series belongs to a program the run file does not start is `not_run`, with the `program` it needs: no rules file that Prometheus loads holds it, so it can never fire, and the record still lists it.
A rule that reads a series of a program the run starts is evaluated: a listener series absent from the build at the head still makes its rule `not_served`.
The run file's programs alone decide `not_run`, never a scrape: `job.not-served` passes a `not_run` rule only when the record's run file starts no program of its series, and fails one whose program the run starts.
Two controls show that a listener series missing at the head keeps its rule `not_served` and never makes it `not_run`.
`runs/controls/h-v-job-drop-listener-series.yaml` is `runs/h-v-job-head.yaml` with `controls/h-v-job-drop-listener-series.patch` on its listener's build, which registers no `envoy_sessions_without_consumer` gauge, so that build's `/metrics` lacks the series.
Prometheus still loads `envoy_session_without_consumer`, the record reports it `not_served` with that series missing, no rule is `not_run` for the listener, and `job.not-served` fails while every other clause passes.
The driver applies the patch to the build's checkout with `git apply`; before a run, check it from the root of a checkout at the build's commit with `git apply --check packages/envoy/loadtest/envoyload/controls/h-v-job-drop-listener-series.patch`.
`controls/h-v-job-not-run-from-scrape.patch` is a mutation of the harness that no run file names: its `readMetricsAtStart` reports `not_run` each rule whose every series the start's `/metrics` answers lack, rather than leave `not_run` to the run file's programs and the fixed map.
Apply it to a copy of the harness's checkout, never to a checkout another run or role uses: from the copy's root, `git apply --check packages/envoy/loadtest/envoyload/controls/h-v-job-not-run-from-scrape.patch`, then `git apply packages/envoy/loadtest/envoyload/controls/h-v-job-not-run-from-scrape.patch`.
Then, from the copy's `packages/envoy`, `go test -count=1 -run '^TestTheEvaluatorReportsARuleOfAnOlderBuildAsNotServed$/^a_listener_series_the_head_lacks_makes_its_rule_not_served$' ./loadtest/envoyload/` fails: the copy reports `envoy_session_without_consumer` `not_run` for the listener, where the test requires `not_served` with its missing series.

## The profiles file

`loadtest/envoyload/profiles.yaml` holds every version of the profile.
A version that is not built from a 7-day reading of production is marked `provisional`; the first version, `provisional-measure-2026-12-01`, is built from the earlier measurement of production, and each axis names its section of that reading or `assumed` with its basis.
A version built from a 7-day reading is not provisional, and its name holds the reading's first day (`r1-2026-12-14`).
`TestEveryCommittedProfileVersionHoldsEveryAxis` loads every committed version and names each axis a version lacks, apart from the native path's four, which only a native run requires.
`loadtest/envoyload/profiles-measured-2026-12-24.yaml` is the deciding run's measured profiles file, which the render's `-profiles` reads, of one version, `measured-2026-12-24`, since a native run reads a file of one version.
It holds spec v100's inputs of the deciding run (κ_f, A, c, the context cap and the replicas), each with the source and capture v100 cites; `session_starts_and_ends_per_min` from INFRA-8286's reading of the measured day's busiest hour of session starts, which the version takes as the stricter of starts and ends; `live_sessions`, `registrations_per_s`, `topics_per_session`, `burst` and the five axes a native run does not offer, each with the source `provisional-measure-2026-12-01` cites, by the architect's decision; `profiles.yaml`'s rules; and the stream limits as rig settings (below).
v100's server version and container limits are the harness's own settings ("A native run's limits"), which the file names in a comment.

```yaml
schema: 1
rules:
  ten_times:
    multiplier: 10
    keep: [recipients_per_message_by_kind, topics_per_session]
  stress:
    fanout:
      axis: recipients_per_message_by_kind
      multiplier: <n>
    topics:
      axis: topics_per_session
      multiplier: <n>
versions:
  - name: provisional-measure-2026-12-01
    provisional: true
    built_from: <the reading the version was built from>
    axes:
      live_sessions: {value: <n>, source: <section of the reading>}
      session_starts_and_ends_per_min: {value: <n>, assumed: <basis>}
      stored_per_s_by_family: {value: {<family>: <n>}, source: <section>}
      recipients_per_message_by_kind: {value: {<kind>: [{recipients: <n>, share: <fraction>}]}, source: <section>}
      registrations_per_s: {value: <n>, source: <section>}
      topics_per_session: {value: [{topics: <n>, share: <fraction>}], source: <section>}
      roles_held: {value: <n>, source: <section>}
      role_sends_per_s: {value: <n>, source: <section>}
      webhook_deliveries_per_s: {value: {<route>: {<event>: <n>}}, source: <section>}
      burst: {value: <n>, source: <section>}
      question_map_per_s: {value: 85, source: <section>}
      recipients_per_message_by_family: {value: {<family>: [{recipients: <n>, share: <fraction>}]}, source: <section>, capture: <capture>}
      absent_sessions: {value: <n>, source: <section>, capture: <capture>}
      contexts_per_session: {value: [{contexts: <n>, share: <fraction>}], source: <section>, capture: <capture>}
      copied_body_bytes_per_s_by_family: {value: {<family>: <bytes a second>}, source: <section>, capture: <capture>}
    native_inputs:
      context_cap: {value: "<n>", source: <section>, capture: <capture>}
      replicas: {value: "<n>", source: <section>, capture: <capture>}
      stream_limits:
        ENVOY_MAILBOXES: {value: "<bytes>", source: <rig setting and its reason>, capture: <the node reading it is sized from>}
        ENVOY_NOTIFICATIONS: {value: "<bytes>", source: <rig setting and its reason>, capture: <the node reading it is sized from>}
        ENVOY_CONTROL: {value: "<bytes>", source: <rig setting and its reason>, capture: <the node reading it is sized from>}
```

Each axis holds `value` and exactly one of `source` and `assumed`, and may name its `capture`, the file or command its source was read from; a `capture` beside `assumed` is refused.
A `null` value is a missing value, never a measured zero: `absent_sessions: {value: 0, …}` is a measured empty population.

The last four axes and `native_inputs` are the native path's.
A native run reads the one version of its measured profiles file, and `RequireMeasuredNative` (`profiles_native.go`) refuses, naming each: a provisional version; an axis the native run offers that is assumed or names no capture; each native axis the version lacks; a family histogram of a family `bus.SubjectFamily` does not name, a routed family stored with no histogram, or a family fan-out copies nowhere whose histogram names a recipient; and each `native_inputs` entry that is missing, has no source or capture, or is not a value the run can apply.
No value stands in for a missing one.

`absent_sessions` counts sessions, as production's absent population is read, never contexts: the schedule draws each absent session's contexts from `contexts_per_session`, as it draws a live session's.

`copied_body_bytes_per_s_by_family`, β_f, is each family's data bytes a second copied to session recipients: the sum over the family's stored messages of each one's data bytes times its session recipients, over the window's seconds.
It sizes each native source's body: a source of family f carries β_f ÷ κ_f data bytes, the bytes of one session copy, where κ_f, the family's session copies a second, is its `stored_per_s_by_family` times the mean of its `recipients_per_message_by_family`, in the sessions the plan draws (`nativeBodyBytes`).
The render works each body out once, from the version's own one-times values, never from a scaled profile: a scale changes the rate of sources and copies, never the size of a body, so under the fanout stress each topic and GitHub message's recipients are multiplied by the profile's `rules.stress` multiplier and each body keeps its size.
It refuses, naming each, a family whose copies the axis names no bytes of, a family it names bytes of with no copies, and a family whose body is below its smallest source, the envelope of the step's first source on the family's shortest subject, which no padding shrinks (`nativeSmallestSource`), naming its body and that size.
The resolver's own schedule carries the resolved profile's β_f ÷ κ_f, so that the axis scales alone ("The axes and their measures").

`stream_limits` holds the byte limit of each stream fan-out writes, ENVOY_MAILBOXES, ENVOY_NOTIFICATIONS and ENVOY_CONTROL, which the setup applies as that stream's `MaxBytes`, with discard new: a full stream refuses a write, and fan-out's copy waits unsettled until room frees.
The render refuses a missing limit, one that is not a whole number of bytes above 0, and a limit of a stream the run does not write.

`stream_limits` are rig settings, not measured inputs: the deciding run uses none of the provisioning table's rows or values, and the rig makes its own stores from `topology`'s fixed settings, which declare no byte limit for the three streams; v63's retained-bytes mark is applied after the run, against INFRA-7052's later limits (spec v100, "What the deciding run uses").
A measured profiles file sizes each stream from the run node's file store, so that no stream refuses a write outside the full-store phase, and names that reason as each limit's `source` and the node reading as its `capture`; the run's trace fails a run in which one does (`room_refusals`, "The native driver").
`profiles-measured-2026-12-24.yaml` holds 28 GiB for the three streams: a `build-nosandbox-c4d` node's 256 GB boot disk gives 137,475,843,700 B of allocatable ephemeral storage, and the pod requests the driver's 16 GiB and each NATS container's 4 GiB beside its store, ⌈1.1 × 28 GiB + 1 GiB⌉ = 32 GiB, 124 GiB in all.
It shares them as the short runs' streams held their bytes at the end of their one-times phase (`phases[0].fanout_streams` of the scan arm's record under `testdata/fanout-table/`): ENVOY_MAILBOXES 19,192 MiB, ENVOY_NOTIFICATIONS 9,465 MiB and ENVOY_CONTROL 14 MiB, each rounded down to the MiB.
A margin run fits them on one assumption: its ladder stops by its own rules, and fan-out stores at most 938 copies a second on each partition, twice the 469 the short runs' full-store drain gives, so the ladder is expected to stop at rung 4 at 1 partition and at rung 20 at 32, where ENVOY_MAILBOXES peaks at about 17.3 GiB.
Where fan-out's real rate passes that, the room check fails the run and names the stream: a rig limit the run reports, not a finding about fan-out.
`fill_mailboxes` still lowers ENVOY_MAILBOXES' limit live from the provisioned one ("The full-store phase").

The run gives fan-out no soft limit, no reserve, no reading age and no sender rate, and makes no sender-budget reservation: the driver passes each replica the context cap alone of the native inputs, and a profiles file that still writes `reading_age`, `clock_rate_error` or `reserved_streams` is refused.
`testdata/profiles-native-synthetic.yaml` holds synthetic values for tests alone; no run file reads it.

`rules` holds for every version: `ten_times` multiplies each axis by `multiplier` but the axes in `keep`, so the recipient and topic distributions stay; each stress profile is the ten-times profile with its one `axis` multiplied again by its `multiplier`.
Where the fanout stress's axis is `recipients_per_message_by_family`, it multiplies the topic and GitHub families' histograms and leaves each session family's draws as they are, since a direct subject names one session; a version whose session family's histogram has a bucket above one session is refused at the render, and `from-queries` refuses such a histogram.
`envoy-profiles show -scale` names them `10`, `fanout` and `topics`, beside `1`.

### The axes and their measures

The run measures each axis from the harness's own record over a phase's steady window, from the ramp's end to the end of its schedule, never from a program's metric, and writes it under `phases[].offered` of `results.json` by the axis's name.

| Axis | Value in the profile | Measure in the record |
| --- | --- | --- |
| `live_sessions` | sessions | the mean of the 10-second counts of registered simulated sessions |
| `session_starts_and_ends_per_min` | starts a minute, and ends a minute alike | `starts` and `ends`: session starts and session ends a minute |
| `stored_per_s_by_family` | messages a second by subject family | the harness's own ordered consumer on the stream, each subject given its family by `bus.SubjectFamily` of the build under test; it sees each stored message, delivered or not |
| `recipients_per_message_by_kind` | a distribution by recipient kind | the mean, by kind, of the eligible recipients the harness computes for each stored message |
| `registrations_per_s` | registrations a second | registrations a second |
| `topics_per_session` | a distribution | the mean of the topics each registration names |
| `roles_held` | roles | the mean of the 10-second counts of roles the simulated sessions hold |
| `role_sends_per_s` | role sends a second | role sends a second |
| `webhook_deliveries_per_s` | deliveries a second by route and event | deliveries a second by route and event |
| `burst` | stored messages in the busiest minute | the stored messages of the busiest minute |
| `question_map_per_s` | requests a second | question-map requests a second |
| `recipients_per_message_by_family` | a distribution of recipient sessions for each subject family | for each family, the histogram of the distinct eligible sessions of the contexts `nativeLedger` gave each message stored in the window |
| `absent_sessions` | sessions, each holding contexts drawn from `contexts_per_session` | the mean of the 10-second counts of the absent sessions registered |
| `contexts_per_session` | a distribution | the mean of the 10-second means of the contexts of each live session |
| `copied_body_bytes_per_s_by_family` | data bytes a second copied to session recipients, by subject family | for each family, the sum over the window's stored sources of each one's data bytes times its eligible sessions, the distinct sessions of the contexts `nativeLedger` gave it, over the window's seconds |

`phases[].offered.keep_alives_per_s` is no axis: it is the sessions' own keep-alive registrations a second over the same window.
`registrations_per_s` and `topics_per_session` leave them out, so they measure the profile's axes, and the two registration rates together count every answered registration of the run's sessions in the window.

On a native run the record writes each axis it does not offer, `recipients_per_message_by_kind`, `roles_held`, `role_sends_per_s`, `webhook_deliveries_per_s` and `question_map_per_s`, as `null`, and names it with its reason under `phases[].offered.not_offered`: the run starts no listener, role service or Dispatch.

Each axis scales alone: the resolver keeps every axis independent of the others.
A multiplier of 2 on a distribution axis doubles each value, so its mean doubles and its shape stays.
Each session's registration interval is the live sessions divided by the registrations a second.
The recipients of each message come from the size of the subject universe that the sessions' topics are drawn from, never from the session count or the topic count.
`TestEachAxisScalesAloneAndLeavesTheOthers` has a row for each axis.

The question-map route is `GET /api/v1/references/questions` with a person's credential, or its successor where the build under test answers the first with 404 (the route probe, "Results").
The first version's 85 requests a second is the measured rate; the polls route mix of `loadtest/routes-polls.txt` (64.2 a second) is its cross-check.

### Comparing a version with a traffic reading

```sh
go run ./loadtest envoy-profiles compare -version <version> -traffic <traffic.json>
go run ./loadtest envoy-profiles show -version <version> -scale 10
```

`compare` reads a traffic reading's `quantities`, whose entries each carry `id`, `value`, `unit`, `window`, `source`, `command` and `object`, one entry for each quantity and statistic.
For each axis it takes the entry this table names, and names each axis whose value differs from it by more than 20% (for the two distribution axes, by the statistics their entries give).
It compares none of the native path's four axes, which come from readings of their own, not from the traffic table.
`testdata/traffic-one-axis-25.json` is the form it reads.

| Axis | Traffic entry |
| --- | --- |
| `live_sessions` | T5, peak-hour maximum |
| `session_starts_and_ends_per_min` | T6, peak hour |
| `stored_per_s_by_family` | T1, peak hour, by family |
| `recipients_per_message_by_kind` | T3, the distribution |
| `registrations_per_s` | T10, peak hour |
| `topics_per_session` | T7, the distribution |
| `roles_held` | T8, peak-hour maximum |
| `role_sends_per_s` | T9, peak hour |
| `webhook_deliveries_per_s` | T14, peak hour, by route and event |
| `burst` | T1 and T14, busiest minute |
| `question_map_per_s` | T21, peak hour |

### A version's axes from a day's query answers

```sh
go run ./loadtest envoy-profiles from-queries -day <YYYY-MM-DD> -query-commit <commit> \
  -stored <stored_messages answer> -recipients <recipients answer> -fanout-bytes <fanout_bytes answer> \
  -day-flags <day flags> [-absent <absent sessions answer> -absent-query <repository path>] -out <axes.yaml>
```

`from-queries` reads the answers of the query files of `packages/envoy/docs/queries/` on `legion/INFRA-8286`, each run with `duckdb -jsonlines` over one measured UTC day, `-day`, at the commit `-query-commit` names, and writes to `-out` the axes they measure in the profiles file's form, as a measured version's `axes` hold them:

- `stored_per_s_by_family`: each family's stored messages of `stored_messages.sql` over the day's 86,400 seconds;

- `recipients_per_message_by_family`: each family's histogram of session recipients, `recipients.sql`'s `histogram` part, which counts no dead letter, each bucket's share its messages over the messages the histogram counts of the family; its `recipients` and `left_out` parts count every message and recipient kind, so no axis reads them;

- `copied_body_bytes_per_s_by_family`: each family's `bytes_times_recipients` of `fanout_bytes.sql` over 86,400;

- `absent_sessions`: the most absent sessions of any minute in `-absent`'s answer, one row of `minute` and `absent` for each minute of the day, from the query file whose repository path `-absent-query` names.

Each axis names as its `source` the query file's path, the branch, the commit and the day, and as its `capture` the answer file and its SHA-256 (`<path> sha256:<hex>`); none is assumed.
An answer with no `histogram` part leaves `recipients_per_message_by_family` out, and a run with no `-absent` leaves `absent_sessions` out; each prints one line naming the axis missing, and no other value stands in for it.
The queries count recipient sessions, the unit the plan draws and the record measures; the contexts of a session are `contexts_per_session`, an input of its own.

`-day-flags` is the measurement's flag of each day, one JSON object of `day` and `native` a line; a day whose readings saw the native path's bucket is flagged native.

It refuses, writing nothing, naming the file, the family, the minute or the day and the value: a day the day flags name no row of or flag native; a family `bus.SubjectFamily` does not name; a family `stored_messages.sql` and `fanout_bytes.sql` do not both hold, or that the histogram holds and they do not; a family whose stored messages differ between those two, which one day's reading of one stream counts alike, or that the histogram counts more of than they store; a count below 0 or not a whole number; a family's row or a histogram bucket repeated; a line that is no JSON object; and an absent answer with a minute outside `-day`, a minute repeated, or not every one of the day's 1,440 minutes.

## Results

### Where they go

Each attempt writes under its own folder:

```text
gs://<bucket>/results/<folder>/envoy-harness/<run id>/<pod uid>/
```

A retried pod has another pod UID, so a retry never writes over an earlier attempt.
The driver writes through the storage JSON API with the pod's metadata credential; no token goes in the Job's text.
Before a run, check that no age-based deletion rule of the bucket matches the folder: some `results/<name>/` prefixes have one.
Inputs staged under `gs://<bucket>/in/<folder>/envoy-harness/` (a corpus, a git bundle) expire after 14 days, so stage them again when needed.
The Job reads a git bundle at the generation its render names and checks its SHA-256.
The driver reads a corpus's staged objects as they are when it reads them, at no pinned generation: it refuses a `manifest.json` whose SHA-256 is not the run's `manifest_sha256` and a file that differs from the manifest, and records the generation of the `manifest.json` it read.

Each object is written once: it is created on the condition that no object of its name exists (`ifGenerationMatch=0`), and the record cites it by its name, size, SHA-256 and generation.

| Object | Written | Holds |
| --- | --- | --- |
| `started.json` | once, before any build | `$defs.started` of `testdata/results-v1.schema.json` |
| `events-<n>.jsonl` | from `events-0.jsonl`: one part for an immediate observation, and bounded parts for replay deliveries and step-end request/session timings ("Event parts") | the observations, one `$defs.event_part_line` a line |
| `reads/<sequence>-<server>-<path>` | at the end of each step, once for the notification stream's description (`reads/<sequence>-cluster-stream-info.json`) when the cluster is prepared, and after each consumer sample's timed read | each R4 read's raw answer ("Step reads"): the heap profile and its `debug=1` text, `/varz`, each `/jsz` page, `/raftz`, `memory.current`, `memory.stat` and each `/subsz` read, named by the run's six-digit read sequence, the server and the read's monitor path or cgroup file with each `/`, `?` and `&` written `_` (`reads/<sequence>-nats-0-_raftz`); and each answer a consumer sample stored ("R3: counts, times and reads"): `cluster-consumer-stream-info.json`, `cluster-consumer-list-offset-<n>.json` and `cluster-consumer-info-<consumer>.json` for each answered send, and each `/jsz` page of a kill window's sample, and each `/varz` of a restarted server it read, under its server's name |
| `audit/<server>/…` | in the audit run | its `/subsz` readiness reads, its quiet, step and drain `/varz` reads and its system-account answer |
| `audit-subjects.json` | at the audit run's end | the tally by whole API subject |
| `output/<instance id>/<stream>-<n>` | while each child runs | its stdout or stderr, part by part ("Process output") |
| `metrics/<instance id>-<n>.prom` | at each scrape the record cites | a program's raw `/metrics` answer |
| `artifacts/<path>` | after an external test's child exits, or during a load run's shutdown evidence | each expected artifact; for load, each existing NATS server log as `artifacts/<name>.log`, and on a native run each replica's log as `artifacts/fanoutproto-<i>.log` and the trace of every request its replicas sent as `artifacts/fanout-requests.jsonl.gz` |
| `snapshot/<stream>/part-<n>`, `snapshot/sessions.json.gz`, `snapshot/manifest.json` | in a snapshot's build, at its quiet point | each stream's archive in parts of at most 64 MiB, the sessions' state and the manifest; the snapshot's index goes to the results folder's `snapshots/<id>.json` ("Warm starts") |
| `results.json` or `failed.json` | once, last | the end record, `testdata/results-v1.schema.json` |

### Attempt states

| Row | State | Event | After |
| --- | --- | --- | --- |
| A1 | none | the driver starts | `started.json`, before any build |
| A2 | started | the driver records an immediate observation or drains a batch of recorded observations | one more `events-<n>.jsonl` |
| A3 | started | a build cannot be fetched (a digest that does not exist) | `failed.json` with the build's error, `status: failed` and `load_offered: false` |
| A4 | started | the workload ends and every child output and finalizer has finished | `results.json` with `status: complete`, written once, only after the final `process_output` manifests and the finalizers' verdicts; a drain, EOF, flush or finalizer that fails or passes the bound writes `status: incomplete`, never `complete` |
| A5 | started | the pod is killed (memory, the deadline, a lost node) | no end object; once the Job's conditions read `Complete` or `Failed`, the judge reads the attempt as killed, which fails the check |
| A6 | killed or failed | the Job retries the pod | a second attempt under a new pod UID; the judge reads the newest attempt and names each earlier one |
| A7 | started | the deadline is 300 seconds away | the driver starts no further observer preparation, build, setup, command or phase, ends the one running, runs the same finalization inside that reserve and writes `results.json` with `status: cut_short`, which fails the check |
| A8 | started | a load run writes no event part for 10 minutes ("The progress watch") | the driver ends the run at once, runs the same finalization and writes `failed.json` with `status: failed` and the `workload` failure `no progress for 10m0s`; its driver exits non-zero, as at every failed attempt |

`complete` says that the attempt ran and stored its evidence; the judge decides each clause.
Every status but `complete` lists its reasons in `failures`, each with a `kind` and a `detail`.
Every load record in `results.json` keeps all load sections.
An unobserved cluster is `null`.
The schema permits that only for `cut_short`, `incomplete` or `failed` with `load_offered: false`.
Preparation retains each server or stream it observed before a cut or failure.
A collection is empty only when no work of its kind began.
Records that completed or offered load retain the strict observed-cluster schema.

### The progress watch

A load run's progress watch (`watchProgress`) ends the run once it has written no event part for 10 minutes (`progressBound`): no process sample, no progress event and no other event ("Event parts").
It ends the run at once, failed, with the reason `no progress for 10m0s` (row A8), so the Job runs the run's next attempt as for any failed attempt, and `envoy-job launch` reads no complete Job of an attempt the watch ended.
Outside its schedule, whose sampler writes a process sample each 10 seconds, a step writes a progress event (kind `progress`, `StepProgress`) each 30 seconds in which it finished an operation (`reportProgress`), so a step that finishes one a minute writes one a minute at least.
Each holds the step's phase and index, its stage (`preparing`, `restoring` on a native step's warm start, `catching_up` on a native step's catch-up wait, `snapshotting` on a build's snapshot, `settling` or `recording`), the sessions it starts or carries before its clock and how many it has (`sessions`, `sessions_started`), the sessions it stops before its clock and how many it has (`stops`, `sessions_stopped`), how many operations it has finished (`operations`), each such start, carry and stop, and each poll of a wait, and once the catch-up wait has polled, its sequence and lowest checkpoint (`catch_up`).
None of a step's reads that reports nothing lasts past 5 minutes, a native step's read of its stored kinds the longest, so the watch ends no run that progresses.

### Finalization

Every run ends the same way, inside one 120-second bound that lies within the 300-second deadline reserve; `finalization` in the record gives each step's time.
Shutdown-evidence collection, artifact uploads, finalizers and successful end publication share that deadline.

1. Keep the settled workload cut: the metrics, taps and transcripts as the phase's fence left them.
   The driver records the cut (`workload_cut_at`) once the hooks of `before_end_stop` return, after every observer's settle, and before the sessions end and `run_end_stop`; a run that ends before then records its cut when its workload ends.
2. Stop the measured programs and the workload's producers, every remaining listener and native replica among them (`run_end_stop`), while any start hold of a control still denies.
   Keep the NATS servers, the audit subscriptions and the capture of shutdown evidence running.
3. Collect each listener's Wait result, both of its output EOFs and its spool flush, and each native replica's from its supervisor's answer ("The native driver").
4. Finalize every `process_output` manifest.
5. Complete the shutdown evidence: run all `programs_stopped` hooks, then close the observer connections that send JetStream API requests the audit counts.
6. In the audit run only: the drain, the last reads and the markers of the API audit tally, so that the API calls of the shutdown fall inside both of its totals.
7. Run each finalizer in order on the completed evidence, the recorded workload cut and a detached snapshot of the load sections after shutdown evidence refreshed them; each returns its verdict record for `finalizers`.
8. Write the one `results.json`.

A timeout, a missing Wait result, EOF or flush, or a capture error makes the record `incomplete` or `failed`, and no finalizer's admission runs on incomplete evidence.
After the bound, the supervisor ends each child it owns by its exact process id.
An already-timed-out finalization can publish its failure once under a separate deadline capped by the remaining 300-second reserve and the attempt's deadline.
A failed or stalled end publication returns its error; the driver does not retry an ambiguous write or extend the successful finalization budget.
Load shutdown evidence stores each existing NATS server log, and each native replica's log, byte-for-byte as `artifacts/<name>.log`, with its size, SHA-256 and object generation in `execution.artifacts`; on a native run it first ends each native replica whose program still runs, through its supervisor's `term`, reads the replicas' largest counts, takes their last requests into the trace and stores it as `artifacts/fanout-requests.jsonl.gz`, and last reads the launcher's admission record into `cluster.native_jobs`.
The shutdown hook artifact `artifacts/driver-programs-stopped.json` records the moment, phase, start and end, and each hook's observer, start, end and error, for audit and non-audit runs.
This collection runs under the same finalization bound after child output is final, including when workload preparation or a sample failed; it does not depend on observer-finalizer admission.
It snapshots the file while the NATS server still runs, so it does not claim to include later server output.
An unreadable or unstored existing log is a finalization failure, with its path in `execution.missing_artifacts`.

### Process output

The supervisor opens each child's stdout and stderr pipes before it starts the child, and streams their bytes, unfiltered from byte 0, into contiguous numbered parts under `output/<instance id>/`.
A native replica is no child of the driver: it runs in a container of its own, and its output is its log artifact ("Finalization"), not an entry of `process_output`.
`process_output` in the record has one entry per child process:

- `program`, `instance_id`, `pid` and `started_at`;
- `streams`: for `stdout` and `stderr`, each part's `index`, `offset`, `length`, `object`, `object_generation` and `sha256`, the stream's total `bytes`, whether it reached `eof`, whether its spool was `flushed`, and each read, write or flush `error`;
- `wait_result`: the child's exit code or signal and its time, `null` until its Wait returns.

A killed child has its actual Wait result and EOFs, never a successful exit.
A reader rebuilds the exact bytes from the parts; a gap between parts, a hash that differs, an error, a missing EOF, a missing flush or a missing Wait result makes that output incomplete.
After a part write fails, the spool stops writing that stream but keeps draining and counting every byte from both child pipes.
It retains at most the failed part, records how many later bytes it discarded, and makes snapshots and finalization report incomplete evidence rather than silently truncate.

### Identities

- **The run:** `run_id`; `run.file` and its SHA-256; `run.effective`, the run file as the driver applied it, with the render's flags and the `-observers` override; `run.checks`, `run.variant`, `run.expect_fail`, `run.must_pass` and `run.knobs`.
- **The attempt and the Job:** `attempt.pod_uid` and its times; `job.name`, `job.uid` and `job.pod_name`, which the judge checks against the saved Job record.
- **The harness:** `harness.commit`, each harness control with its SHA-256, the `loadgen` binary's SHA-256, the Go version, the rules file (`packages/envoy/alerts/delivery.rules.yaml` rendered at the harness commit, beside the committed production render `packages/envoy/alerts/delivery.rules.rendered.yaml`) and the Prometheus version and archive digest.
- **Each build under test, apart from the harness:** what the run file asked for (`commit`, `digest` or `baseline`), the resolved commit or digest, tags, linker flags, test build flags, controls, settings, `before_counters`, the relay log setting, the binary's SHA-256, the build's error, and `served_series`, the listener's served-series list at a commit, which only a run that selects an observer other than `core` writes ("The observer driver handle").
- **Each process generation:** the program map ("Programs and their identities").
- **The cluster:** the NATS server version, the chart archive's path and SHA-256, the rendered configuration's SHA-256, each server's name, id and loopback ports, each account with whether it has JetStream, and each stream's replica count from `/jsz`.
- **The profile:** each phase's version, whether it is provisional, its scale or steps, its axis multipliers and the run's seed, under `phases[].profile`.

### The routes each build serves

At its start the driver asks each route the run uses of each build but the probe's, which serves `/metrics` alone and starts after this route probe, and records it in `routes` with its answer.
A route a build answers with 404 is not served.
A workload or event that needs a route its build lacks is recorded in `not_run` with the route; that fails no run of a build with `before_counters: true`, and fails any other.

### R3: counts, times and reads

A delivery is one pair of a stored message and one of its eligible recipients, which the harness computes from its own session, topic and role state.

| Field of each phase | What it counts |
| --- | --- |
| `counts.stored` | the messages the ordered consumer saw stored, delivered or not |
| `counts.eligible` | the deliveries the harness owes |
| `counts.delivered` | the deliveries with at least one receipt in a transcript |
| `counts.delivered_twice` | the deliveries whose recipient read two stored copies of the message: on a native step two frames of different mailbox sequences, on the listener any second frame |
| `counts.reread` | a native step's deliveries whose recipient read one stored copy more than once, frames of the same mailbox sequence; absent from a run on the listener, whose frames name no copy. A nonzero `reread` is a harness fault the record names, and the deciding run's correctness reading does not count it as fan-out's |
| `counts.lost` | the deliveries with no receipt by the settle, whose recipient was not intentionally absent; a stored message no transcript received is lost, never left out |
| `counts.withheld` | a native step's GitHub deliveries with no receipt by the settle that fan-out withheld as its freshness rule allows: the recipient's mailbox holds fan-out's `repository_withheld` marker of the source, and the pass records show no pass fresh enough for it ("The native driver"); counted apart from `lost`, and absent from a run on the listener |
| `counts.absent` | the deliveries to intentionally absent recipients, counted apart |
| `counts.gaps` | the gap notices, counted as the client reads them |
| `counts.storage_to_receipt` | the time from storage to each first receipt: p50, p99 and max |
| `lost_deliveries` | each delivery `counts.lost` counts, as that count counts it: the session, and the stored message's `stream_seq`, `subject` and `stored_at`, and on a native step what the lost-delivery guard read of the recipient's mailbox (`copy`); empty where it counts none |
| `lost_copies` | a native step's `lost_deliveries` by the state of each one's `copy`: `stored`, `absent` and `unreadable`; `null` on a run on the listener |
| `decision_trace` | a native step's fan-out decision trace: `intended`, its phase's `decision_trace`, and `observed`, what the replicas' own "fan-out decision trace" lines since the phase's switch say, `on`, `off` or `unknown` ("The native driver"); `null` on a run on the listener |
| `fanout_streams` | a native step's streams fan-out writes, ENVOY_CONTROL, ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS, each as its leader answered `STREAM.INFO` at the step's end, after its settle, the full-store phase's step among them: its stored `bytes`, `messages`, its byte limit `max_bytes` and `read_at`; a read that failed keeps its `error`, with no value, and its stream stays in the record; `null` on a run on the listener |
| `stored_kinds` | a native step's stored messages and keys of fan-out's stores and of the load's receipt and presence writes, by kind of the driver's closed list, inside and outside the full-store phase, with each store's messages of no kind, read once the step's measures are collected ("The stored kinds"); `null` on a run on the listener |
| `copy_lag` | a native step's copy lag, each copy's stored time less its source's over the copies of the sources stored in its steady window, as `count`, `p50_ms`, `p99_ms` and `max_ms` ("The stored kinds"); `null` on a run on the listener |
| `hot_recipient` | a native step's hot recipient over its steady window: `session_id`, `offered_copies_per_s`, and its `copy_lag` and `receipt_latency`, each as `count`, `p50_ms`, `p99_ms` and `max_ms` ("The stored kinds"); `null` on a run on the listener and where the window offered no session a copy |
| `jetstream_api_requests` | a native step's JetStream API requests: every `$JS.API` request the replicas' proxies read from its ramp's end (`from`) to its end (`to`), their total, their rate a second and their count by API family (`request_trace.go`); `null` on a run on the listener |
| `copy_acks` | a native step's copy writes' acknowledgements: every publish on a session mailbox subject the replicas' proxies read from its ramp's end (`from`) to its end (`to`), timed from the proxy's read of it to its read of the PubAck, as `publishes`, `unanswered`, `p50_ms`, `p99_ms`, `p999_ms` and `max_ms`, in all and by replica (`by_replica`), with the run's arm (`layout`), the proxy's own share in `cluster.proxy_added` ("The native driver"); `null` on a run on the listener |
| `offered_load` | a native step's offered load, its schedule's messages issued open loop with a bound ("Offered load"): the bound and its basis, the publishes issued and the most awaited at once, each moment at the bound and their total, each publish's issue delay from its instant, and over its steady window the publishes due and issued and whether it was driver-limited (`OfferedLoad`); `null` on a run on the listener |
| `registration_load` | a step's scheduled registrations as an offered load, each issued at its instant through an open loop with a bound ("Offered load"), recorded as `offered_load` is; `null` where the step schedules no registration |
| `settled_at` | when the step's drain and settle ended; `null` where the step ended before them, as at a failure, so its counts hold what was owed at `comparison_cut_at`, not what was lost, and `events.no-loss` reads them as incomplete |
| `comparison_cut_at` | when the step took the transcripts it counts |

Every duration is in milliseconds as `count`, `p50_ms`, `p99_ms` and `max_ms`; with no sample the three statistics are `null`, never 0.
The record holds each value below, and the last column names the event-part lines that hold each value or the records it comes from ("Event parts").
`r3_summary`, the line written when the workload ends, holds the aggregate fields of the table except `replay.answers` and `faults`, with references to the individual observations' parts.
The harness writes each individual request or session timing once in the event parts; `results.json` keeps the aggregates and part references, not another list of those timings.
Each session's registration answers and frames are kept whole in its phase's `registration_transcripts` and `recipient_transcripts` in `results.json` ("The session driver").
Timing checks decode only the registration, stop and frame fields they need, once per relevant phase.
They reconstruct the exact live session set from successful registrations and successful session deletes at the event boundary, including earlier phases for carried sessions.
A replica kill further selects only sessions assigned to its `instance_id`; a same-count list containing another known session does not establish coverage.
Judges that do not check timings leave the transcripts undecoded.

| R3 asks for | Field | Event-part lines |
| --- | --- | --- |
| the offered load | `phases[].offered` | `r3_summary` |
| the answer time of each send and publish | `phases[].answers.send_direct`, `send_role` and `publish`, each with its answers by outcome; `publish` holds the listener's HTTP topic publishes and the harness's native publishes; `request_answers` names the individual observations' parts | `request_answer`; aggregates in `r3_summary` |
| the time until each session is current again after a reconnect of every session | `events.reconnect_all[].current_again`, with `not_current`; `timing_observations` names the individual observations' parts | `current_again`; aggregates in `event` and `r3_summary` |
| the time from a replica's kill to the next delivery to each of its recipients | `events.kill_delivering_replica[].next_delivery`, with `no_delivery`; `timing_observations` names the individual observations' parts | `next_delivery`; aggregates in `event` and `r3_summary` |
| the time until the stream accepts again after a server's loss | `events.kill_nats_server[].stream_accepts_again_ms` | `event` (the `kill_nats_server` record), `r3_summary` |
| the answer time of each webhook delivery | `phases[].answers.webhook` and `replay.answers` | `request_answer` for profile webhooks; `webhook_delivery` for corpus replay, never both for one delivery; aggregates in `r3_summary` and `replay.answers` |
| the time of each revoked session's last message on each path | `events.revoke_credential[].sessions[].last_message_by_path` (`direct`, `role`, `topic`) | `event` (the `revoke_credential` record), `r3_summary` |
| the JetStream consumers with their names every 10 seconds | `consumer_reads` (`interval_s`, `reads`, `missed`, and `max_gap_s`, the longest time between the starts of two consecutive reads of a step's schedule, which `events.consumer-reads` allows up to 10% over `interval_s` for the time a read takes to start) | `consumers`, one line for each read; `r3_summary` |
| the key-value writes a second of each bucket, from the schedule's clock to its end, so none of the step's session starts before it | `phases[].kv_writes_per_s`, by bucket | `r3_summary` |
| the stream bytes read for each delivered message | `phases[].stream_bytes_per_delivered`, with `stream_bytes_read` | `r3_summary` |
| the stored bytes and messages of each stream fan-out writes at each native step's end, beside its byte limit | `phases[].fanout_streams` | `r3_summary` |
| the peak and end memory and CPU of each process | `processes[]`: `peak_memory_bytes`, `end_memory_bytes`, `peak_cpu_cores`, `end_cpu_cores` and `cpu_seconds` of each program generation, each NATS server's container, each native replica's container and the harness, and each NATS server's `container` and each replica's `replica_container` (below) | `process_sample`, with the values so far at each sample; `r3_summary` |
| each planted fault | `faults.<name>`: a made fault holds every measured field; a failed, refused or not-run one holds the fields it read before it stopped and its `boundaries`, and its `error` says why | `event` (the fault's record) |

Each phase entry has its `step` index, `started_at`, `ramp_end_at` and `ended_at`, and, in a run that selects an observer other than `core`, its `offered_labels` ("The observer driver handle").
Its `request_answers` has `parts`, the event-part names, and `count`, the number of observations assigned to that phase and step across preparation, ramp, steady load and settling.
Parts can also contain unscoped preparation probes; those rows keep null `phase` and `step` and do not count toward the phase.
Each request carries its own phase and step, so another step's answers cannot become this step's offered traffic.
A request's `answer_ms` is its monotonic duration, and its `answered_at` is its `started_at` plus that duration, so a wall clock the host adjusts during a request moves neither.
The answer aggregates use only that step's completions in `[ramp_end_at, ended_at)`, including HTTP refusals, transport failures and native publish errors.
The rows outside that steady window remain available with their `window` label.
Corpus replay uses the same recorded delivery times for its phase aggregate and `replay.answers`; the latter includes all deliveries of that replay.

The answer time of a publish covers the harness's own native publishes as well as the listener's HTTP topic publishes.
A profile's recipient kinds are `session`, `role` and `service_durable` (`profileRecipientKinds` in `profiles.go`), none of them an HTTP topic publish, so the `publish` samples of a profile's own messages come from their native publishes.
A drive's HTTP topic publishes still count as HTTP `publish` answers: `resend_in_process` posts its team and captured publishes to the listener's `/v1/messages/publish`.
The harness's native publishes are each profile message's JetStream publish, each recovery probe until the stream accepts one again (`kill_nats_server`, and a drive's stream freeze), the stored messages of `takeover_stalled_handback` and `webhook_replay_in_process`, and the core publishes of `undecodable_role_envelope` and `unreadable_role_frame_kept`.
Each native row records one outer publish, including the SDK's own retries within the call; it holds the call's `transport`, `subject` and outcome, never its payload.
A profile message's observation starts before `workloadRaw` encodes its envelope and ends when `js.Publish` returns.
Other JetStream observations start just before the publish call; core observations start just before the publish and end when its connection's flush answers or either call fails.
A JetStream publish (`nats_jetstream`) ends in `pub_ack`, JetStream's acknowledgement that a stream stored the message, with its `stream_seq`, or in `publish_error`.
A core publish (`nats_core`) ends in `flushed`, the server's answer to its connection's flush after the publish, which shows that the server read it and acknowledges no storage, or in `publish_error`.
None of these is an HTTP status: the timing verdict refuses a row whose outcome is not its own transport's, such as an HTTP status on a native row or `pub_ack` on an HTTP row.
An HTTP row names `transport: http`; a row captured before `transport` was written names none and is an HTTP row.
The filler write of `takeover_stalled_handback` is not recorded: it only fills the stalled proxy's socket, and no answer of the server ends it.
R4's `publish_ack` ("Step reads") keeps its own population, the profile messages' publishes that JetStream acknowledged, and takes the same encoding-inclusive time as each one's `pub_ack` row.

The HTTP transport and each native publish capture completion before recording the answer, so recorder locks, spill I/O and uploads extend neither the observation nor R4's `publish_ack`.
The recorder buffers at most 256 raw observations before spilling a batch to a local file; concurrent callers can each be spilling one batch.
At step end the harness streams that file to event parts in batches of at most 256 rows, without holding the response-record mutex during file or object-storage I/O.
It removes the local file after that drain.
Only the numeric steady-window samples needed for the exact nearest-rank percentiles grow with the step's traffic; they are discarded after the aggregates are computed.
Failed and partial steps drain their collected observations too.

Each reconnect or replica-kill event's `timing_observations` has `parts` and `count`, including sessions with no observation.
A `current_again` row measures from the reconnect event's `started_at` to that session's first successful registration at its assigned new listener, within the existing settle bound.
A `next_delivery` row measures from the actual `killed_at` to that session's first frame received at or after the kill, through the step's `ended_at`.
It includes every recipient assigned to the killed replica, not only recipients of the post-move stores.
The harness chooses the earliest receive time in the transcript, not its append order or the frame's storage time.
`timing_observed_through_at` on the kill event is that step-end boundary.
The post-move stores, their waits and their failure policy are unchanged; a recipient with no qualifying frame by step end increments `no_delivery`.
An unobserved answer or frame keeps its session identity with null `observed_at` and `ms`; its known `origin_at` remains present.
If the kill itself did not occur, `origin_at` is null too.
These rows describe what each session read while assigned to a listener, not which process an opaque reply inbox identifies.
The timing verdict reads the cited parts and compares the individual observations, source transcripts, origins, boundaries and aggregates.
Old captured summaries remain readable, but summary-only, missing-recipient or inconsistent timing evidence cannot establish full timing coverage.

A value not read is `null`, never 0.
An absent load section `replay`, `evaluator` or `audit` is written as explicit `null`, never omitted.
Each child generation keeps its last successful resource sample if it ends during a `/proc` read; a process that later reuses its PID is not charged to that generation.
A read or parse error from a live child still fails the step.
`/proc/<pid>/io` requires each of its seven counters exactly once, in any order; zero values and unknown fields are allowed.
During a harness-planted NATS outage, the node keeps reading container memory without inventing a live process or CPU sample.
The resource summary keeps its last real CPU measurement until restart.
After restart, it adds each retired generation's last observed CPU ticks to the current generation's ticks.
PID and process start time identify each generation.
A decrease in the same live generation, an unexpected death, or a live process or cgroup read failure still fails the run.
Each NATS server's entry of `processes` has `container`: its container's `memory.current`, `memory.max`, `memory.events` and `cpu.max` (`quota_usec` and `period_usec`, `quota_usec` null for no limit) and its server's `GOMEMLIMIT`, from its node's last read-cgroup answer of a process sample, each `null` where that answer did not read it.
An OOM kill that `memory.events` counts (`oom_kill` above 0) fails the run as an unexpected death does, and the failure names the container's state.
A node that answers no read-cgroup of a process sample within 30 seconds loses its server: `container.lost_at` is set, the other values stay its last answer's, and the run fails naming them.
The kubelet's OOM kill of a whole container ends `envoy-node` with its server, so no answer can read that kill: the record then holds the last state read before it and the lost server.

Each native replica's entry of `processes` is a program's, `memory_source` `cgroup`: each process sample reads its container through its supervisor's read-cgroup, as it reads a server's, and takes the replica's memory from the container's `memory.current` and its CPU from `cpu.stat`'s `usage_usec`, since the container holds the program and its supervisor alone; a read that gives no `usage_usec` fails the sample.
A replica whose program ended with no `term` or `kill` of the harness fails the sample, as a dead server does; a stopped or killed replica's container is still read.
Its `replica_container` holds the container's `memory.current`, `memory.max`, `memory.events` and `cpu.max` from the last answer, with the same OOM and lost rules as a NATS container, and `windows`: for each step, its steady window (`kind: steady`, from `ramp_end_at` to `ended_at`), and in a step where the harness killed or paused a replica, the rest of the step from that moment (`kind: after_fault`, `fault` naming the event or fault), over which the survivor serves alone.
Each window holds the samples in it, `peak_memory_bytes`, the most `memory.current` a sample read, `peak_cpu_cores`, the most CPU between two samples in turn, and `mean_cpu_cores`, the CPU from its first sample to its last, each null where its samples give none.
The serving replica's share of its limits is `peak_memory_bytes` over `memory_max`, and its CPU cores over `cpu_max`'s `quota_usec`/`period_usec`; the deciding run compares each with 60% of the limit, and no clause of the harness judges it.
A kill's `killed_at` is when the driver read its supervisor's answer, which comes once the program ended, so it lies up to the driver's 20 ms read poll after the kill itself.

If the step's sampler fails, the failure record puts the labeled sampler cause before the schedule's cancellation error.
Consumer reads wait for authorization reloads to finish because NATS temporarily removes the account's JetStream API import.
For a native node, the harness observes completion through `/varz`'s `config_load_time`, not the acknowledgement of SIGHUP.
The read-start time includes that wait.
One consumer read (a sample) is the stream's `STREAM.INFO`, every page of its `CONSUMER.LIST` and a `CONSUMER.INFO` of each name a page answers in `missing`, and it lasts at most `bus.RequestTimeout`, 10 s, whatever the step's deadline: a server can drop such a request and never answer it.
A `STREAM.INFO` or `CONSUMER.INFO` with no answer after one second is sent again, once a second, until one send answers or the sample's bound ends; neither starts a gather on the server.
A clustered server answers a page once it has gathered the info of each consumer the page lists, and after four seconds it answers with each consumer that did not answer in `missing` (nats-server's `jsClusteredConsumerListRequest`); a page sent again before that answer would start another gather.
So a `CONSUMER.LIST` page with no answer five seconds after its first send, a second after the server's gather, is sent once more, and never before, so two gathers of one page never overlap; a page that would be due again sooner fails the sample instead of being sent.
Every send stays open until the sample ends, and the first answer of any send of a request is the one the sample uses.
The pages of a sample are requested together: offsets 0, 256, 512 and so on, as many pages of 256 as the `consumer_count` of that sample's `STREAM.INFO` needs, at least one.
The server gathers each clustered page on a goroutine of its own, so the gathers of one sample overlap.
While the last page is full or its `total` reaches past the pages requested, the pages after it that the total needs, at least one, are requested together too.
A page is full when its positions, the distinct names among its consumer infos, `missing` and `offline`, reach 256.
NATS 2.15.1 can omit missing consumer infos and can also include an all-peers-offline placeholder whose configuration has a name but whose top-level name is empty.
The placeholder and its `missing` name occupy one position, not two.
A standalone server can return 256 healthy infos plus offline names in the same page because its limit counts healthy infos, not all positions, so its next page repeats infos the page held.
Each name a page answers in `missing` is read with `$JS.API.CONSUMER.INFO.<stream>.<name>` as soon as its page answers, and these direct reads run together.
The sample is complete only when every page and direct read answered within the bound, each name in `missing` has its info from the server or the server's `consumer not found` (error code 10014), which records it as gone, and no page names an `offline` consumer.
An `offline` entry makes the sample incomplete and increments `missed`, even when every request answered within the bound; the other pages and direct reads are still waited for, as evidence.
A refused or undecodable first answer of a request ends the sample at once, and so does a page at an offset below its `total` that holds no position.
The read counts once in `reads`; a sample that is not complete, within the bound or at all, is one `missed` read, keeps its error and the consumers of the pages and direct reads answered before it ended, and fails the step.
No request a server answered is sent again, no later answer of an answered request is used, and no earlier sample stands in for one.
`values` holds the infos of the answered pages, less each name a page lists in `missing` or `offline`, then the infos of the direct reads, each consumer once by name.
Each `consumers` line keeps `at` (the timed read's end), `values` and any `error`, and adds `started_at`, the whole sample's `duration_ms`, `source` (`api`), `requests`, `pages` and `direct_reads`.
Each request holds its `name` (`STREAM.INFO`, `CONSUMER.LIST offset <n>` or `CONSUMER.INFO <consumer>`), `started_at` (the first send), `sends`, `answered_at` (the first answer of any send, null if none answered) and `send_records`, each send in the order they began with its `started_at`, its `answered_at`, null if no answer came before the sample ended, and `raw`, its answer.
Each answer of each send, `STREAM.INFO`'s and a later answer of an answered request included, and a refused or malformed answer too, is stored unchanged through `storeRead` under `reads/` after the timed read ends and releases the authorization-reload lock.
No file or object-storage call occurs inside the timed sample, and storage uses the caller's context, not the sample's ended context.
Each `pages` entry names its request and retains `total`, `offset`, `limit`, `consumer_infos` (the raw info-entry count), `missing`, `offline` and `raw`, a reference to the stored answer the sample used, with its exact size, SHA-256 and generation.
Each `direct_reads` entry names its request and its consumer (`name`), and retains `gone` and `raw`, as a page does.
The referenced JSON retains every field and every consumer info, including placeholders and fields the harness does not parse.
Earlier accepted replies remain stored when a later request goes unanswered; no absent reply is invented.
If storage fails, that send, and the page or direct read that used its answer, has `raw: null` and `error`, and the step fails without retrying the write or changing the timed read's result.
Samples remain sequential on the ten-second cadence; a slow sample delays the next start, and `max_gap_s` still measures actual start-to-start gaps.
At a step's end the sampler's read in flight is waited for, never cut, so that wait ends within the same bound.

During a planted server kill the sampler reads the servers the kill left running instead of the API, since no `CONSUMER.LIST` or `CONSUMER.INFO` answers for a group with no leader (`readKillWindow`).
`kill_nats_server` opens a kill window when the harness asks the server's node for the kill, and each sample until the window ends is a `/jsz` sample.
A `/jsz` sample reads the step's `/jsz` query of each server the kill left running, paged as the step reads its pages ("Step reads"), within the same 10 s bound, and takes no authorization-reload lock.
The sample in flight when the window opens gives up its API read, keeps none of its rows, and reads `/jsz` within what is left of its own bound.
A server serves one of the sampler's `/jsz` reads at a time.
A read waits for its server's answer past its sample's bound, with no client timeout, since nats-server goes on building an answer its client gave up on, and a read still unanswered when the next sample is due fails that sample, which begins no read.
The sample is complete once every server read answered and the answers together name as many consumers of the stream as any answer's `consumer_count`.
A server that does not answer, a consumer no answer names, and a sample past 10 s each make the sample one `missed` read that fails the step, as an API sample's failure does.
`values` holds each consumer the answered pages name, once, by name, as the first server read that names it answered it, with `num_pending`, `num_waiting` and `cluster.leader` null: a follower's values of those are not the leader's.
The window ends at the first complete sample whose answers name, for every consumer, the same leader on a live server; the next sample reads the API again.
A live server is one the kill left running, or the killed server once the harness's restart of it has completed (`kill_nats_server` after its `down_for`) and the server has answered a read of its own since then: during an election a follower's `cluster.leader` can still name the killed server, so a name alone ends nothing.
No read the harness already makes is that server's own and timed between its restart and the next sample, so each `/jsz` sample after the restart reads `/varz` of the restarted server alone, beside the `/jsz` reads, until one answer comes from it (its `server_name`) by the sample's cut, the time its last `/jsz` read answered; that read's failure fails nothing, and the restarted server's `/jsz` is never read.
An answer that comes after the cut is kept in `restart_reads` with its own times and counts in no sample, so the next sample reads that `/varz` again.
A `/jsz` sample's line has `source` `jsz`, no `requests`, `pages` or `direct_reads`, and `jsz_reads` and `kill_window`, and `restart_reads` where it read a restarted server.
Each `jsz_reads` entry names its `server` and holds each page the read began, with `started_at`, `completed_at`, `object` and `error` as a step read holds them and its reply stored unchanged after the timed read, and the read's `error`, null where it answered.
`kill_window` holds `killed`, the servers the window's kills took down, `started_at`, when the harness asked for the kill, `ended_at`, when the last answer of the sample that ended the window came, null in the samples before it, and `restarted` once a restart completed: each restarted server with `restarted_at`, when the harness's restart of it completed, and `answered_at`, when its `/varz` first answered since then, null until it has.
Each `restart_reads` entry names its `server` and holds its `read`, timed as a step read with its answer stored unchanged after the timed read.
A run with no planted kill reads the API in every sample.

The focused paging cases run from `packages/envoy`:

```sh
go test -count=1 -parallel=1 -timeout=3m \
  -run '^(TestConsumerPaging.*|TestIncompleteLoadRunPreservesNATSServerLogs|TestAKillWindow.*|TestTheSampleInFlightAtAKill.*|TestAJszSample.*|TestASurvivorServesOneSamplerJszReadAtATime|TestALeaderOnTheKilledServerIsLiveOnceItsRestartCompletedAndItAnswered|TestAnInfoRequestWithNoAnswerIsSentAgainEachSecond|TestAPageWithNoAnswerIsSentOnceMoreAfterTheGather|TestASampleFailsWhereAnInfoRequestStaysUnansweredOrAPageIsSentAgainInItsGather)$' ./loadtest/envoyload
```

`TestConsumerPagingAtScaleOne2169` retains the scale-1 population of 2169 and the ten-second whole-sample bound.
Its cases separate a healthy complete traversal, and a first page with eight missing names, one of them offline, which must fail as incomplete once each missing name was read directly.
Two cases must complete with every page answering after four seconds: the captured page 0 of a three-server run (`testdata/captured/reads/`), whose two `missing` names are then read directly, and nine pages that each answer one name in `missing`, one of which the server answers `consumer not found`.
Three controls must each fail the sample: a direct read that stays unanswered, an `offline` name, and a page answered after the bound.
In each case every page is sent at the sample's start and each direct read when its page answers, each once where it answers in time; the unanswered direct read is sent again each second, and the late page once more five seconds after its first send.
These cases test the reader against a scripted server; only a run on a three-server cluster shows a live sample's pages overlapping.

`TestAnInfoRequestWithNoAnswerIsSentAgainEachSecond` answers a `STREAM.INFO`, and in another case a `CONSUMER.INFO`, only on its third send, a second after the second, and checks every send's start, answer time and stored answer, including an earlier send's answer that came after a later send's, which the sample does not use.
`TestAPageWithNoAnswerIsSentOnceMoreAfterTheGather` leaves a page's first send unanswered; its second send, five seconds in, answers four seconds later and completes the sample.
Two controls must each fail the sample (`TestASampleFailsWhereAnInfoRequestStaysUnansweredOrAPageIsSentAgainInItsGather`): a direct read no send answers, sent each second to the bound, and a page due again two seconds into its gather.

The kill window cases kill `nats-2` of a three-server cluster through the workload's own node exchange and serve the other two servers' `/jsz` from a script.
`TestAKillWindowRunsFromTheKillToTheFirstAnswersThatNameALiveLeaderForEveryConsumer` reads the API before the kill and after the window, and `/jsz` from the kill until the first answers that name one live leader for every consumer, with the window's start and end in the record; a consumer with no leader, one led by the killed server and one the survivors name different leaders for each keep the window open.
`TestTheSampleInFlightAtAKillReadsTheSurvivorsJszWithinItsOwnBound` kills three seconds into a sample whose page never answers: it completes at seven seconds with no API row, or misses at ten where the survivors answer eight seconds after the kill.
`TestAJszSampleRecordsTheLeadersOwnFieldsAsNullAndEveryOtherFieldAsAnswered` checks the null fields, every other field as answered, the stored pages and their times, and the schema.
Three controls must each fail the sample: a survivor that does not answer and a consumer no answer names (`TestAKillWindowSampleFailsWhereASurvivorDoesNotAnswerOrNoAnswerNamesAConsumer`), and a second read started beside an unanswered one (`TestASurvivorServesOneSamplerJszReadAtATime`, which also reads a server again once it answered).
`TestALeaderOnTheKilledServerIsLiveOnceItsRestartCompletedAndItAnswered` restarts `nats-2` through the node exchange: a leader the survivors name on it keeps the window open while the restart is under way and after it completed while its `/varz` has not answered, and the first sample in which that `/varz` answers ends the window.
Its other rows hold the cut: an answer at the cut ends the window, while an answer that comes after the cut and before the sample collects its read, or one that names another server, keeps it open.
`TestAKillWindowEndsAtTheFirstSampleWhoseLeadersAreAllOnLiveServers` keeps the window open at a consumer with no leader after the restarted server answered, and ends it at the next sample, whose leaders are all on the survivors or the restarted server, without reading that server again.
These cases use no real server kill; the proof is an `h-v-events` run on a Job.

### Event parts

Each line of `events-<n>.jsonl` is one JSON object with `at` and `kind`.
The load workload also writes `value`, the record of that kind; its timing kinds require the typed value in `$defs.event_part_line`.
`at` is the time the harness wrote the line, except for `request_answer` (`answered_at`), `current_again` and `next_delivery` (`observed_through_at`), and `webhook_delivery` (the time the delivery was sent).
`event_parts` in the record lists each part with its size, SHA-256 and generation.
Immediate observations occupy one part each.
Replay deliveries and step-end request/session timings use at most 1,000 lines per part (`replayLinesPerPart`), preserving observation and part order.
The request collector separately bounds its in-memory raw buffer at 256 rows (`answerBatchSize`) and spills full buffers locally before the step-end drain.
Every drain closes, removes and detaches its spill file, including when the final spill or upload fails, so another step cannot replay stale rows.
Replay phase counts and steady-window summaries come directly from the same `webhook_delivery` observations; replay rows are not copied into that local spill.
The load workload writes these kinds (`emit` and `recordReplay` in `workload.go`, and the timing-part writers in `timings.go`):

| Kind | Written | `value` |
| --- | --- | --- |
| `process_start` | for each program generation the harness starts, once it is ready, each probe generation's among them | the generation's entry of `programs[]` at that time |
| `process_end` | for each probe generation the probe's control kills (`ProbeControl.Kill`), once its Wait result and both EOFs are in | `program` (`probe`), `instance_id`, `signal` (`SIGKILL`), `signaled_at`, `ended_at`, and `wait`, its Wait result with both EOFs as a kill's `process_wait` evidence holds it |
| `route_probe` | once, after the first generation of each listener and of Dispatch starts, before the probe starts | every route probe, as `routes[]` holds them |
| `dispatch_seed` | once in a run with Dispatch, after the harness makes its `LOAD` project and seed issue | `project` and `artifact_id` |
| `process_sample` | before the first step, at each sample of a step's sampler, before each `SIGKILL` and `SIGTERM` the harness sends a replica and each `SIGKILL` the probe's control sends, and after the last step | each process's `R3Process`, as `processes[]` holds them, with its peak and end values so far |
| `consumers` | at each sample of a step's sampler, and once more at each step's end | `at`, healthy `values`, `error` for a missed read, `started_at`, whole-sample `duration_ms`, `source`, per-request `requests`, each accepted page's metadata and raw-object reference in `pages`, and each accepted direct read's in `direct_reads`; in a kill window's `/jsz` sample, each server's read in `jsz_reads`, each read of a restarted server in `restart_reads` and the window in `kill_window` (`$defs.consumer_sample`) |
| `request_answer` | at step end, in bounded batches, including failed and out-of-window requests and native publishes | `request_id`, `started_at`, `answered_at`, `request_kind` (`send_direct`, `send_role`, `publish` or `webhook`), `status`, `answer_ms`, `phase`, `step`, `window` (`outside_phase`, `preparation`, `ramp`, `steady` or `settle`), nullable target identifiers `session_id`, `topic`, `route` and `delivery_id`, and `transport` (`http`, `nats_jetstream` or `nats_core`; absent from rows captured before it, which are `http`). An HTTP row's `status` is an HTTP status as a string, or `transport_error`. A native publish is `publish` with its `subject`, null targets and `status` `pub_ack` (JetStream, with `stream_seq`), `flushed` (core) or `publish_error`; no bodies, payloads or authorization headers |
| `current_again`, `next_delivery` | at step end, one row for every session the reconnect or kill acted on, including unobserved sessions | `session_id`, `listener_instance` (the harness's assignment), `event_started_at`, `phase`, `step`, `origin_at`, `observed_at`, `observed_through_at`, `ms`, `stream_seq` and `stored_at`; the last two are null for reconnects or a missing delivery |
| `webhook_delivery` | after a corpus replay, one line for each delivery it sent | `index`, `route`, `event`, `delivery_id`, `status` (`null` for a delivery with no HTTP answer), `answer_ms`, `outcome` (`accepted`, `refused` or `transport_error`), `foreign_secret`, `request_id`, `phase`, `step`, `window`, `started_at`, `answered_at` and `request_kind` (`webhook`) |
| `event` | at each step's end, including failure, one line for each of its events, faults and drives, and after the run-end stop | the `EventRecord` that `events.<name>[]`, `faults.<name>[]` or `drives.<name>[]` holds; the value carries no name |
| `step` | at each step's end | the step's `StepRecord`, as `steps[]` holds it ("Step reads") |
| `r3_summary` | when the workload ends | the `R3Summary` that `SummarizeR3` reads from the record ("R3: counts, times and reads") |
| `driver_hooks` | at each normal workload moment with a hook, once its hooks returned or one failed; shutdown uses the artifact described above | `moment`, `phase` (null at every moment but `phase_start`), `started_at`, `ended_at`, and `hooks`, each hook's `observer`, `started_at`, `ended_at` and `error`, null where it passed |

Registration answers and frames have no kind of their own: each phase's `registration_transcripts` and `recipient_transcripts` in `results.json` hold them whole, and an `event` line can hold, in its `evidence`, copies scoped to the sessions its event acts on ("The event catalogue").
A frame record's `ListenerInstance` is the listener the session was assigned to when the frame came, not one read from its `ReplySubject`.
Side A's own observer, `core`, writes no line.
The recorder accepts any line with `at` and `kind` (`AttemptRecorder.WriteEventPart` in `results.go`), and another side's observer, registered with `RegisterObserverImpl`, receives that recorder in `Prepare`, so a run with such an observer can hold kinds this table does not list.

### Step reads (R4)

At the end of each step the driver reads from each NATS server: the heap profile on `prof_port` in its default form and as `/debug/pprof/heap?debug=1`, `/varz`, `/jsz?accounts=true&streams=true&consumers=true&config=true` with each of its pages, `/raftz`, and the container's `memory.current` and `memory.stat`.
In a planted kill's window the consumer sampler reads the same `/jsz` pages of each server the kill left running ("R3: counts, times and reads"), apart from these reads and outside their window.
In the run with no audit it also reads `/subsz?subs=1&test=$JS.EVENT.ADVISORY.API` of each account, which must list no subscriber (`advisory_subscribers`).

- **One five-second window.**
  The driver collects the reads at once.
  Each read keeps its start and completion times, and `collection` spans the earliest start to the latest completion on any server.
  A span over 5 seconds, a missing read or a missing page fails the step (`within_5s: false`).
- **The MemStats section.**
  The `debug=1` form ends with a `# runtime.MemStats` section.
  `memstats` holds each value of it by its `runtime.MemStats` name in snake case; `Stack`, `MSpan` and `MCache` print two numbers each, which become `stack_inuse` and `stack_sys`, `mspan_inuse` and `mspan_sys`, and `mcache_inuse` and `mcache_sys`.
  `memstats_sum_holds` says whether `sys` equals `heap_sys` plus `stack_sys`, `mspan_sys`, `mcache_sys`, `buck_hash_sys`, `gc_sys` and `other_sys`, as Go's `runtime.MemStats` states.
  A section that is missing (`memstats: null`) or does not sum fails the step.
- **Latency.**
  Each step records the publish-acknowledgement and fetch latency (`publish_ack`, `fetch`).
  `publish_ack` holds each profile message's publish that JetStream acknowledged, from before envelope encoding to the successful publish's return, excluding recording and spill I/O.
  Its `pub_ack` row holds that same time; failed publishes and the harness's other publishes have only their `request_answer` rows.
- **The audit run's reads.**
  The audit run's steps carry `including_audit_advisories: true`, so its reads stay apart from those of the run with no subscriber.

The stepped schedule has six load points, 1, 2, 4, 6, 8 and 10 times; the first stepped run's record shows how long the `debug=1` read takes at ten times.

### The API audit record (R10)

The audit run is the stepped run of `h-v-memory` again, with the same profile version, seed, builds, programs and reads, plus the audit connections.
`api_audit.go` holds the tally:

- **The connections** (`audit.connections`): one to each server, as `harness-audit`, to that server's own URL, with peer discovery off and no reconnect.
  Each records the server's id at connect and makes one subscription, `>` in `AUDIT`; a disconnect, a second subscription, a dropped message or a slow-consumer event fails the tally of each step it touches, and no dropped advisory is counted.
- **Readiness** (`audit.readiness`): before the first `/varz` read, `/subsz?subs=1&test=$JS.EVENT.ADVISORY.API&acc=<account>` of each server and account lists that server's audit connection.
- **The quiet point** (`audit.quiet_point`): each server's first `/varz` read comes before any program that makes JetStream API calls starts, the harness's own among them, with `api.inflight` absent or 0.
- **The steps** (`audit.steps`): each server's two `/varz` reads by `now` and `jetstream.stats.api.total`; the advisories of accounts with JetStream that its connection received, that name that server and whose `timestamp` lies between its two reads; the tally by API operation (the subject with each name cut to `*`, by the committed table of `api_subjects.go`), by client name, by server and by account; the advisories with no client (`no_client`); the advisories of accounts without JetStream, apart (`no_jetstream_accounts`); any `$JS.API.CONSUMER.MSG.NEXT.` pull (`next_pulls`), which fails the tally; and any client name no program of the map uses (`unknown_clients`), which fails it too.
  A step passes when it holds at least 2,000 such advisories and their total is within 5% of the sum of the changes of `api.total`.
  The advisories of a connection the program map files as an observer's, the observer connection's ("The observer driver handle"), stand apart by client name in `observers`: `by_client` and every total count them, as the servers count them, and no measured program made them.
  A program generation's ordinary and operation users are filed under that generation's connection name, whatever name an auxiliary client chooses; for a listener this is `envoy-listener <instance_id>`.
  The probe shares its holder session's user, so it remains attributed by connection name.
- **The drain** (`audit.drain`): after every program stops, `api.inflight` absent or 0 and `api.total` equal at two reads 10 seconds apart; then the system account's `$SYS.REQ.SERVER.<id>.VARZ` answer, which is the server's last read; then a marker on `$JS.EVENT.ADVISORY.API` through that server's audit connection, whose arrival alone closes that server's tally.
- **The whole run** (`audit.whole_run`): the two totals agree within 1%.
- **Whole subjects** (`audit.subjects`): the tally by whole subject, in `audit-subjects.json` beside `results.json`.

### Other parts of the record

- `evaluator`: the Prometheus version, the rules' paths, the intervals (the probe scraped each 10 seconds, the listener and Dispatch each 60 seconds, the rules evaluated each 30 seconds, the alerts read each 5 seconds), each override, each `/metrics` answer read at the start (its status, SHA-256 and size, its body stored as `metrics/<instance id>-0.prom`), and each rule's status (`served`; `not_served`, with the series a build lacks; or `not_run`, with the program it needs, which the run file does not start) and each change of its state in Prometheus's `/api/v1/rules`, with the time the harness first read it (`read_at`) and the rule's evaluation (`at`).
  Prometheus reports a rule `unknown` until its first evaluation, with the zero time as its `lastEvaluation`: the record keeps that state with its `read_at` and `at` null, which is no evaluation of the rule and no state of its alert; `inactive`, `pending` and `firing` each come from an evaluation.
  A read fails on a rule state that is none of these four, and on `inactive`, `pending` or `firing` with no `lastEvaluation`; `/api/v1/alerts` holds only `pending` and `firing` instances, and a read fails on any other.
- `replay`: the corpus's name, source, manifest object, SHA-256 and generation, whether each staged file matched its manifest, the stated and offered rates, the deliveries sent, their answers by status and their answer times, and the `foreign_secret` deliveries sent and refused.
- `finalizers`: each observer's finalizer, with its verdict and its record.
- `setup`: each setup hook that ran, in the order it ran ("Setup hooks"); a run with no setup hook has none.
- `comparison`: side B's object, by `testdata/comparison-v1.schema.json`. `results-v1.schema.json` requires only its `schema` version, so a record of side A alone is valid with no `comparison` and no side B schema.
  At most one finalizer of a run sets it (`FinalizerResult.Comparison`): a second, which the failure names with the first, or one that is no JSON object whose `schema` is a whole number of 1 or more, fails the finalization; the record keeps the comparison of the first finalizer that set one, where it is such an object.

## The corpus manifest

A replay reads a corpus of either of two forms: version 1, below, the fixture corpus's, or the generator's own form ("The generator's corpus").
`LoadAndVerifyCorpus` tells them apart by `manifest.json`: one with a nonempty `generator` string and no `schema` is the generator's, and any other is version 1.

A version 1 corpus is a directory: its `manifest.json`, in the form of `testdata/corpus-manifest-v1.schema.json`, and the body files it names.
Every path in it is relative to that directory.

| Field | What it holds |
| --- | --- |
| `schema` | `1` |
| `name` | The corpus's name, which every run that replays it records. |
| `deliveries` | Each delivery: its listener `route` (`/webhook/github`, `/webhook/slack`), its `headers`, its `body_file` and the body's `body_sha256`; optionally `body_bytes`, its `event` and `action`. |
| `source` | `fixtures`: the fixture corpus, the one corpus `envoy-corpus` writes. |
| `files` | The SHA-256 of each other file the directory holds. |

A reader ignores a field it does not know.

`loadgen envoy-corpus` builds the fixture corpus from the committed bodies of `scripts/fixtures/github/` and the Slack bodies of `loadtest/envoyload/testdata/slack/slack-*.json`, byte for byte.
GitHub's handler refuses a delivery without `X-GitHub-Delivery` and `X-GitHub-Event`, so `envoy-corpus` writes those two headers of each GitHub delivery: `X-GitHub-Event`, its event from the committed map of fixture file to event in `corpus_events.go`, and `X-GitHub-Delivery`, `fixture-<the fixture's file name without .json>`.
The fixture corpus's name is `fixtures-<sha256>`, where `<sha256>` is the hex SHA-256 of `manifest.json` as `envoy-corpus` writes it with `name` set to the empty string; a fixture that another change adds makes a new name, never a drift under the old one.
The fixture corpus holds only this public repository's committed test bodies, so it holds no delivery that another build may not read.

`envoy-stage corpus` copies a corpus directory to `gs://<bucket>/in/<folder>/envoy-harness/corpus/<name>/` and prints each object's generation and SHA-256; it takes the render's `-bucket` and `-results-folder` and the directory as `-dir`.
Before it replays, the driver reads every staged file back and refuses a file whose SHA-256 differs from the manifest, since any build account may replace an object under `in/`.

### The generator's corpus

`loadtest/cmd/webhook-corpus` writes a production-shaped corpus in a form of its own, and the replay reads that form as the generator writes it.
Two files describe it:

| File | What it holds |
| --- | --- |
| `manifest.json` | The generator's `generator`, `octokit_commit`, `mix`, `seed` and `test_secret`; `deliveries`, the count of deliveries at the mix; `large_bodies`, one entry for each supplemental body, with its `delivery`, `event`, `bytes`, `phase` and, for a minute template, `template`; `ci_lane_phase`, the failing-CI-lane phase's `minutes`, `body_bytes`, `chunk_bytes`, `source`, `source_sha256` and `padding_field`; `payloads`, the payload of each route, event and action of the mix, with a derived payload's `file` and `derived`; and `files`, the `path`, `bytes` and `sha256` of every file of the corpus but `manifest.json`. |
| `deliveries.jsonl` | One delivery a line: its `delivery` number, `route` (`github` or `slack`), `event` and `action`, `large`, `phase` and `template` for a supplemental body, `body` (its file, `bodies/<n>.json`), `bytes`, and the `headers` it was signed with under `test_secret`. |

The `event` and `action` of a line, and of a payload, are labels: the ones the listener counts the delivery under, not fields of its body.
A GitHub event is the delivery's `X-GitHub-Event`, and its action is the payload's `action`, or `none` for a payload with no `action`, such as `push`.
A Slack event is the listener's kind of the body, `mention` for an inner `event.type` of `app_mention` and `message` for any other, and every Slack action is `none`.
The outer `type` of a Slack body, `event_callback`, is the wire's and never a label.
The labels change no byte of a body: each body is sent byte for byte as the generator wrote it, a Slack body with its outer `type` `event_callback` and a `push` body with no `action` field.
The reader checks a line's route and that a GitHub line has an event, and no other label, so a corpus that an older generator labelled otherwise still reads.

A line is at the mix when it has neither `large` nor a `phase`, whatever its `template`, and every other line is supplemental.
The generator's supplemental lines are the CI-lane phase's `github` `check_run` `completed` bodies: each has `large` and the `phase` `ci-lane`, and the two minute templates also have `template`.

Before it hands anything to a send, an upload or a reduction, the reader checks every entry of `files` against its file, read through the directory's root as for version 1: the path is one plain relative path, and the bytes and the SHA-256 are the entry's.
Supplemental bodies are among those files, and are checked as every other is.
It then requires `deliveries.jsonl` among `files`, and checks the metadata of each derived payload by its route.
A derived payload's `file` is an entry of `files` with the payload's `sha256`, and its `derived` names its source, `from`, with the source's `from_sha256`.
A GitHub derivation names as its `schema` the octokit schema of its event and action, `<event>/<action>.schema.json` (`<event>/event.schema.json` for the action `none`), which the generator checked it against.
A Slack derivation, such as the generated `mention`, has the empty `schema`, since no octokit schema describes a Slack body and the generator checks Slack's documented `AppMentionEvent` fields instead; its entry still carries its source and its `fields_added`, `fields_changed` and `fields_removed`, which reduce writes again as they are.
The reader runs no JSON schema, and changes no byte of a derived payload.
It then reads every line of `deliveries.jsonl`, supplemental lines included, and refuses a line that does not decode, a route other than `github` or `slack`, a GitHub line with no event, and a line whose `body` is no entry of `files` or whose `bytes` differ from that entry's.
Each line counts once, as the index holds it: the reader refuses a count of lines other than `deliveries` plus the entries of `large_bodies`, a count of lines at the mix other than `deliveries`, a count of supplemental lines other than the entries of `large_bodies`, and a corpus with no line at the mix.
It ignores a field it does not know.
Only once all of that has passed does it leave the supplemental lines out.

The replay sends the lines at the mix alone, in a seeded order, not in file order: `ReplayCorpus` draws a permutation of the deliveries at the mix from the run's `seed` (`rng.Perm`) and takes them in that order, from its start again once each was sent, as it does for a version 1 corpus.
It never sends a supplemental line: the harness schedules no CI-lane phase, sends no template once a minute for the phase's 61 minutes and no phase volume, so a supplemental body changes neither the deliveries a run sends nor their order.
After complete verification, the replay retains only the verified body buffers referenced by those deliveries.
It neither reopens files nor copies payload bytes; staging still uses the complete verified snapshot.
Each goes on the route `/webhook/github` for `github` and `/webhook/slack` for `slack`, with its headers, its body, the SHA-256 of that body's `files` entry, its event and its action.
The corpus's name is `webhook-corpus-<sha256>`, where `<sha256>` is the hex SHA-256 of its `manifest.json`, and its source is `webhook-corpus`; a run's `corpus` names it by that name and that SHA-256.
The `test_secret` signatures of the lines are never sent: the replay signs each delivery again ("Signing").
The judge's `replay.public-input` passes only the fixture corpus, whose bodies are this repository's committed test bodies; a replay of the generator's corpus leaves it incomplete, since its record carries no such proof.

`envoy-stage corpus` stages it as it stages the fixture corpus: it verifies the directory with the same reader, then copies `manifest.json` and every file of `files` byte for byte, the manifest last, under `-name`, the corpus's name.
The driver lists the staged files to read back with the same code for either form, so it reads the whole corpus, and verifies it again before it replays.

`loadgen envoy-corpus reduce -in <generator corpus> -out <new dir> -max-body-bytes <n>` cuts a smaller corpus of the same form from one the generator wrote, once the reader has checked all of it, supplemental lines included.
Of each route, event and action it keeps the one delivery at the mix with the smallest body of at most n bytes (the lowest delivery number among equals), never a supplemental line, however small its body.
It copies each kept body, each kept line of `deliveries.jsonl` (in its order) and each kept pair's derived payload byte for byte.
It writes `manifest.json` last, in the generator's field order and indentation: `deliveries` the kept count, `large_bodies` empty, `ci_lane_phase` as the input gives it (and none where the input has none), `payloads` only the kept pairs, each with 1 delivery and its `derived` as written, `files` only the files it wrote, and one added field, `reduced`, last, with the input's `manifest.json` SHA-256 (`from_manifest_sha256`) and n (`max_body_bytes`).
It refuses an output directory that holds anything but one `README.md`, which it keeps, and prints the new `manifest.json`'s SHA-256 on its last line.
`testdata/generator-corpus/` is such a reduction; its `README.md` gives the commands that made it.

### Signing

The replay signs each delivery again at its send, with a secret the driver makes for the run.
Each GitHub delivery gets a new delivery id and `X-Hub-Signature-256`, the HMAC-SHA256 of its body under the run's secret.
Each Slack delivery gets `X-Slack-Request-Timestamp` and its `v0` signature at its send time.
A signature or delivery-id header in the manifest is replaced, never sent as written.
The listener under test takes the run's secrets as `ENVOY_GITHUB_WEBHOOK_SECRET` and `ENVOY_SLACK_SIGNING_SECRET`, and the driver writes them nowhere but its processes' environment; no production secret enters a Job.
The knob `foreign_secret` signs that many deliveries with another secret: the listener refuses each with 401, and the record counts the refusals.
