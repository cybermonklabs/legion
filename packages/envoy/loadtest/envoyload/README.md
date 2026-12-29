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

- **The counters it proves come from another change.**
  This README calls it the delivery change: delivery outcomes, refusals, consumer and restart counts, the relay log records, the probe and the alert rules.
  The harness binds to the names in the code at its head, never to the names this README gives them.
  So it does for the settings this README names as that change's: its relay log setting `ENVOY_RELAY_LOG`, its rules files under `packages/envoy/alerts/` and its `promtool` row of `.github/ci-tools.yaml`.

- **It reads no event line.**
  Of the package `eventline` it uses the subject families alone (`eventline.SubjectFamily`).

- **R1 to R10 are the requirements of the harness's specification.**
  R3 is the events, counts and planted faults, R4 the NATS memory and latency reads, R5 the durable results, R7 the webhook replay, R8 the drive events and R10 the JetStream API audit tally.

The harness has two sides.
Side A, which this README covers, is the Job, the profiles, the events and faults, the reads, the API audit tally, the replay, the drives and the results.
Side B is the comparison of the two changes' counters with the harness's own counts, the probe and its alerts.

## Interfaces other work reuses

| Interface | Where | What it holds |
| --- | --- | --- |
| The run file | "The run file", below; `runs/*.yaml` | the builds, phases, profile version, scale or steps, axis multipliers, events, fault, settle bound, executor and expected failures; `driver` names the session driver, and only `listener` is accepted |
| The profiles file | `profiles.yaml` and `loadgen envoy-profiles` ("The profiles file") | every axis with its measure; the resolver's schedule names sessions, follows, sends and answers, never a transport |
| The session driver | `sessions.go`, the interface `Sessions` ("The session driver") | the workload and the events call only it; `sessions_listener.go` is its one implementation |
| The event catalogue | `events.go` and the catalogue below, between its markers | the events, planted faults and drive events of side A |
| The probe and its control | `workload.go`, the interface `ProbeControl` and `EventContext.Probe` ("The probe") | the probe the driver starts beside a listener, its settings and identities, and the control through which a maker or a hook reads a generation's output, kills it and starts the next |
| The observer driver handle | `workload.go`, `LoadDriver` and `DriverView` ("The observer driver handle") | the six moments of a load run at which registered hooks run, the driver reads, the registration pause, the reader cases' driver-held parts and the interposition in a `gauge_binding_expiry` run's listener NATS path |
| Session identity sources | `workload.go`, `RegisterSessionIdentitySource` ("Session identity sources") | the sessions another side's makers start during a run, reserved by prefix before any server starts: each reserved id's NATS user, the refusals before the authorization is written, and the pool that gives each id to one session |
| The results record | `testdata/results-v1.schema.json` and `loadgen envoy-judge` ("Results") | the offered load by axis, the counts, times and reads, the build identities and the verdict records |
| The corpus manifest | `testdata/corpus-manifest-v1.schema.json` ("The corpus manifest") and the generator's own form ("The generator's corpus") | the deliveries a replay sends: the fixture corpus in version 1, the generator's corpus as the generator writes it |
| The Job, the cluster and the builds | `loadgen envoy-job`, `loadgen envoy-node` and `build.go` ("Where a run runs") | any program by digest or commit, with its settings, against the cluster of `nats/values.yaml` |

## Where a run runs

Each run is one Job on the build farm's MultiKueue manager, in namespace `builds`.
The build farm's heavy-work procedure, which the deployment repository documents, is the authority on its fields, its admission and its sizing; the steps below follow it.

- **One pod, no Kubernetes API.**
  The pod holds no service-account token and makes no `exec`, as `internal/dispatch/legion/legionbench/r8.yaml` runs one.
  Its main container `driver` builds every program, then writes `/work/bin/ready` on the pod's shared `emptyDir`; the containers `nats-0`, `nats-1` and `nats-2` each start `loadgen envoy-node` once that file exists, or end once the driver's end writes `/work/control/stop`.
  No init container runs, so the pod is Ready when its containers start.
  No two harness pods share a node: the Job's required pod anti-affinity keys on `<label domain>/kind: envoy-harness` and the node's host name, since two runs on one node slowed each other's session registrations about fourfold.

- **The image.**
  Every container runs the Legion worker image by its index digest, which carries Go, Bun, `nats-server`, PostgreSQL with pgvector and pg_textsearch, `jq` and `yq`; Dispatch's search migration needs pg_textsearch, which the harness's Postgres preloads.
  Tools the image lacks run pinned through `go run`: `github.com/google/go-containerregistry/cmd/crane@v0.22.1` for `crane export`, and `github.com/nats-io/natscli/nats@v0.5.2` for the spike's stream backup and restore capture (`spike.sh`).
  Prometheus comes from the release archive that the `promtool` row of `.github/ci-tools.yaml` names, checked against that row's digest: the harness sets no second pin.

- **An unsandboxed class.**
  The pod runs unsandboxed, so each NATS container has cgroup v2 files of its own (`memory.current`, `memory.stat`, `memory.max`, `memory.events`, `io.stat`, `io.pressure`) and the drives see real kernel socket queues.
  It runs on demand, so no reclaim cuts a timed run.
  The render's `-compute-class` names the class, which must run its pods unsandboxed and on demand.

- **Default allocations.**
  `envoy-job render` uses `job.yaml.tmpl`'s default resource requests and limits, except each NATS container's (below).
  `size.<label-domain>/source` and each container's sizing JSON identify these as `default-allocations`.
  The render does not read the build farm's live kind measurements.
  The annotations record allocation provenance, not a measurement or capacity result.
  Use the run's measured resource and workload results to assess whether its allocations suffice.

- **NATS servers of production's size.**
  Each NATS container has 5 CPU, and its memory request and limit is the run file's `nats.memory`, `32Gi` by default: the size of each server of the deployed clustered hub.
  Each server runs under `GOMEMLIMIT` by the hub's rule for that memory, ⌊80%⌋ of it in whole MiB (`26214MiB` for `32Gi`; `infra/README.md`, "Sizing"); the container sets it, and `envoy-node` starts `nats-server` with its own environment.
  A run file sets more only with the run whose cgroup peak it is sized from ("Top-level fields"), and never less.
  The record keeps the memory and the `GOMEMLIMIT` each container ran with, read from it ("R3: counts, times and reads").

- **A volume for each NATS server's store.**
  Each NATS container mounts a new volume of its own at `/store`, and its server's JetStream store is the only thing written there.
  On one shared node disk the three servers, the listeners, Dispatch and its Postgres together used up the disk's operations at two times the profile, so a run measured that disk instead of NATS.
  A volume in memory is no substitute: the kernel counts its pages in `memory.current` and `memory.stat`, which R4 reads.
  The volume is sized for its rates, not its room.
  The render's `-storage-class` names the volume's class, which must provision a Hyperdisk Balanced volume at the default rates of its size.
  A Hyperdisk Balanced volume gets 3,000 operations a second and 6 more for each GiB, so 265 GiB gets 4,590, the most that the machine type of production's servers lets their own disks do.
  Its 538 MiB/s is above that machine type's 245 MiB/s, so production's servers might not carry a step in which a server here passed 245 MiB/s.
  A stepped run's report gives each server's peak and sustained operations and MiB a second in each step, from its disk's counts in the process samples, and marks such a step.
  Three such volumes written at the same time by three containers of one node each did 4,607 writes of 16 KiB a second, and 534 to 538 MiB/s in writes of 1 MiB.
  The runs with a step above one time the profile, `h-v-memory` and `h-v-api-audit` among them, set `nats.store_gib: 1000`, which provisions 9,000 operations a second and 1,640 MiB/s per volume.
  These faster disks keep production's disk limit from truncating the NATS memory and latency curves before ten times.
  **A load point from either stepped run does not show that production's disks carry that load.**
  With three 1,000 GiB volumes written concurrently on one build node, each sustained 9,134 to 9,170 writes of 16 KiB a second and 506.6 to 507.9 MiB/s in writes of 1 MiB.
  The record's `cluster.store_volume` holds the volume's class, size and provisioned rates beside production's limits (`production_io_per_s` and `production_mib_per_s`), and marks a higher operations rate with `faster_than_production`.
  Each step holds what each server used of those rates ("Step reads").
  The volumes last as long as the Job's pod object: delete the Job once its record is saved.

- **Dispatch and its Postgres.**
  A run whose profile has a question-map rate above 0 runs Dispatch's server, with a PostgreSQL of its own in the pod and a seed.
  That server takes 400 connections, not PostgreSQL's default of 100: the run's own Dispatch and the Dispatch processes that a drive starts for itself share it.

- **Native proofs and captures are Jobs too.**
  A capture of a real program's output and every native Go proof run as a Job with `executor: external_test` ("External tests").
  Such a Job initializes its own Unix-socket-only PostgreSQL under its work directory, installs pgvector, and gives that DSN to the test instead of any inherited `LEGION_TEST_PG_DSN`.
  The recorded Postgres supervisor stops its server on finalization, including when setup fails; a native test that starts its own NATS server runs it inside the Job, never against the profile cluster.
  Neither ever reads the issue pod's sessions database or any shared database, and neither runs in the issue pod.

- **The machine type.**
  The pod reads no node label.
  The submitter reads the node's machine type from outside while the pod runs, with the two commands in `r8.yaml`'s header, and records it with the run's result.

## Inputs no committed file names

This repository is public.
No committed file, run file or fixture names the build farm's bucket, its label domain, its compute and storage classes, a host or a project id.
So `envoy-job render` takes four required inputs and refuses to render without any of them:

- `-bucket <bucket>`: the build farm's bucket for build Job inputs and results.
- `-label-domain <label-domain>`: the domain of the build farm's label and annotation keys.
- `-compute-class <class>`: the class of the node the pod runs on.
- `-storage-class <class>`: the class of each NATS server's store volume, which the record keeps in `cluster.store_volume.storage_class`.

The values live only in commands typed in a pod and in the issue tracker's records of a run.
The results folder (`-results-folder <folder>`) may carry an issue key, so committed examples use neutral placeholders.
The render's `-harness-commit <commit>` selects the harness's own build.
Its `-merge-commit <commit>` selects the build under test of a run file whose builds have `commit: merge`.
The effective run records both resolved values.

No credential goes in the Job's text or in the stored record, which both hold the run file.
The render refuses a `-repo` with a user part or a credential in it, and a run file with one anywhere in its text; the refusal names the flag, the field or the line, and never prints the value.

### Capture CLI and the spike Job

`loadgen envoy-capture scrub` works on a capture apart from any run.
It reads a raw capture directory and writes a **new** directory; it never edits the raw evidence.

```sh
go run ./loadtest envoy-capture scrub -in "$TMPDIR/raw/capture" \
  -out "$TMPDIR/scrubbed-capture" -rules "$TMPDIR/capture-rules.txt"
```

The rules file has one `<kind> <value>` per line.
Kinds are `host`, `bucket`, `domain` and `identity`; blank lines and `#` comments are ignored.
Declare every private host, bucket, label domain, registry/project/account name, compute and storage class, owner and other private identity that the run used.
Keep this file outside the repository and outside staged build inputs.
Each distinct value gets one numbered placeholder everywhere, including paths; ids, counts, generations and timestamps not declared private remain unchanged.
The command removes each credential that the rules of `capture_scrub.go` find: a credential header, a field, setting, flag or environment entry named as a credential, the argument after such a flag, URL user information and the known token shapes.
The render applies the same rules to a run file's settings, flags and external test.
The command refuses residual private values, unsafe names, links and JSON that the scrub would break.
It also refuses a submitter account, an `omp-session`, a queue name, a compute class, a storage class and a `SESSION` environment entry whose value is no `identity` placeholder: declare that value as an `identity`.
It looks for all of these in the text, in the text with its JSON escapes decoded, and in the content of each field whose name ends in `_b64` or `_base64`, such as a rendered Job's `RUN_FILE_B64`.
It rewrites neither an escape nor an encoded field, so it refuses the file that holds a private value there, and it refuses an encoded field that does not decode to text.
It refuses a credential in a YAML block value (`password: |`) for the same reason.
It writes `scrub-manifest.json` with every output path, its hash and its substitution counts.

**Wire and binary evidence stays byte-exact.**
The scrub never rewrites `.wire` files, non-text files or compressed profiles.
It scans them, including decompressed gzip content, and refuses a file that would need a substitution.
This preserves NATS frame lengths and binary profile records.
The spike cluster uses only public fixture identities, so those captures need no private-name substitution.
The command's refusal is not a privacy pass; scan actual imported captures before committing them.

`spike.sh` stages and renders `spike/job.yaml.tmpl` for the capture spike (production runs render `job.yaml.tmpl` with `loadgen envoy-job render`):

```sh
bash loadtest/envoyload/spike.sh stage -out "$TMPDIR/spike-inputs.tgz" \
  -descriptor "$TMPDIR/capture-descriptor.json" -ci-tools "$TMPDIR/ci-tools.yaml"
# Upload this exact archive under in/<folder>/envoy-harness/; retain its generation and SHA-256.
bash loadtest/envoyload/spike.sh render \
  -image '<image>@sha256:<index digest>' -bucket '<bucket>' -label-domain '<domain>' \
  -results-folder '<folder>' -run '<run>' -session '<session>' -title '<title>' \
  -owner '<owner>' -project '<project>' -compute-class '<class>' \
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

The harness is on the branch `rigs/envoy-load` and not on `main`, so check out that branch, or a branch of your own from it.
No `ci` watches it: where `main` changed something that the harness reads, merge `main` into the branch and run this package's tests once before you trust a run.
For a change to the harness, branch from `rigs/envoy-load`, open a short draft pull request against it, and have its diff read.
After the checks that the change reaches pass, push that same commit to `rigs/envoy-load`; do not squash or merge the draft into another commit.
A run names the harness's commit and each build under test apart, so a run file can measure any build of the listener and of Dispatch, by `commit` or `digest` ("Builds"), without a change of the harness.

Take the run file of the check that you need from "The checks of side A", or write one of your own ("The run file").
A run file of your own stands in `runs/` and is committed before its run, because the judge holds the record to the committed file.

Run each command from `packages/envoy`.
The harness commit must be pushed, or held by a git bundle staged under `gs://<bucket>/in/<folder>/envoy-harness/`.

1. Render the run file into a Job:

   ```sh
   go run ./loadtest envoy-job render -run loadtest/envoyload/runs/<file>.yaml \
     -results-folder <folder> -bucket <bucket> -label-domain <label-domain> \
     -harness-commit <commit> -session "$OMP_SESSION_ID" -title '<session title>' \
     -owner <owner> -project <project> -image '<registry>/<worker>@sha256:<digest>' \
     -compute-class <class> -storage-class <class> \
     -repo https://git.example/owner/legion.git \
     -out "$TMPDIR/<run>.yaml"
   ```

   The render prints the run id it gives this run, and refuses a run file that breaks a rule of "The run file".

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

3. Find the worker cluster that admitted the Job, as the heavy-work procedure's `job-where` step does.
   While the pod runs, watch its pods and follow the `driver` container's log there, and read the node's machine type.

4. Read the Job's conditions on the manager until they read `Complete` or `Failed`.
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
   Judge a full run in a Job of the build farm too, with 2 CPUs and 8 GiB, which is enough for this command's build as well.
   The judge's process held 3.1 GiB at most, on the full `h-v-memory` and `h-v-api-audit` records with their ten-times step, and took about 3 minutes with 8 CPUs.
   With 2 CPUs the whole command took 13 minutes on a full `h-v-profiles` record, its build included.
   It refuses a Job record that is still active or that names another run.
   It prints a verdict for every clause the run requires and exits 0 only when every required clause passes, or when the control's exact expected-failure set fails and every other required clause passes.
   `-record <file>` judges a committed record in place of a run; `-copy <kind>` judges a registered copy of a run's record.
   A record judged with `-record` has its stored objects opened from the archive beside it, `<name>.tar.zst` for `<name>.json`, and the clauses that read them fail where there is none: `events.timings`, `events.count-at-send` where that fault is planted, `memory.memstats`, `replay.answers`, `replay.rate`, `replay.signature` and each check's `not-served`.
   `-copy-of <file>`, beside `-record`, names the record that a made copy of the API audit was changed from ("The checks of side A").
   `-merge-commit <commit>` is required for `h-v-production` and refused for every other check: it names the merge commit on `main` whose builds the run must have tested, which you read from GitHub, never from the record:

   ```sh
   gh pr view <number> --repo <owner>/<repository> --json mergeCommit --jq .mergeCommit.oid
   ```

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
| `checks` | required | The ids of the checks this run serves (`h-v-job`, …). Each is a check of the clause manifest (`clauses.go`); any other is refused. The record keeps the list. |
| `variant` | `normal` | Every check has `normal` and `pre_counter_baseline` (a build before the delivery change, whose receipt and move comparisons are `not_available`); each requires the check's clauses that name no variant in `Only`. A check has another variant where a clause of its manifest in `clauses.go` names it in `Only`, and the table `variantKinds` there gives it its kind: a *case* variant requires only the clauses that name it, and an *addition* variant requires the normal clauses and its own. The case variants are `invalid_build` (the run names a build that cannot be fetched, and its check requires the stored failure, the build error and no offered load: `job.invalid-build`), `repair_window` (`h-v-counters`: `counters.repair-window`), `gauge_two_process` (`h-v-traffic`: `traffic.binding-gauges`) and `gauge_binding_expiry` (`traffic.binding-freshness`). The addition variants are `unrelayed_plant` (the never-relayed plant control of `h-v-events`: its normal clauses and `events.unrelayed-population`), and `hold_each_advisory` and `hold_last_advisories` (the two hold controls of `h-v-api-audit`: its normal clauses and `audit.hold-each` or `audit.hold-last`). A run of a variant of the table is refused, naming the check, where a check's manifest has no clause of that variant, since the judge could never pass it. Any other variant is refused with the table's variants listed. The judge reads each record alone: a check whose clauses are split across case runs passes only when the record of each of its run files passes its own variant's clauses. A variant is fixed in the run file, never chosen after a run. |
| `drive_coverage` | every catalogue drive | An optional non-empty list of distinct drive names from the event catalogue. `h-v-drive-events` requires only the listed drives' evidence clauses, plus `drives.event-exists` and `drives.refusals`. Unselected drives have no evidence-clause verdict in the report. Omission, or YAML null as for the other optional run fields, requires all ten drives, not just those scheduled in the phases. An explicit empty list, an unknown name or a non-drive event is refused. The effective run preserves a list and omits an unset declaration. |
| `driver` | `listener` | The session driver. Every other value is refused. |
| `executor` | `load` | `load` runs the phases below. `external_test` runs the `external_test` command instead ("External tests"). Another side may register an executor by name. |
| `external_test` | none | The command of an external test. Required with `executor: external_test`; a registered executor supplies its own descriptor through the same execution boundary. |
| `results_folder` | the render's `-results-folder` | The `<folder>` of the results path. The render's flag sets the effective value. |
| `harness.commit` | the render's `-harness-commit` | The commit of the harness's own programs: the driver, the evaluator and the rules. The render's flag sets the effective value. |
| `harness.controls` | `[]` | Patches under `controls/`, applied with `git apply` to the harness's checkout before its own programs are built. A control of the harness changes the harness, never a build under test. |
| `observers` | `[core]` | The observers the run starts, from a registry. `core` is side A's. `envoy-run -observers <list>` overrides the file's list, and the record keeps both. An unknown observer is refused, never left out. An observer registers its hooks on the running driver in its `Prepare` ("The observer driver handle"), and a run that selects an observer other than `core` makes the observer user and writes the record's fields only observers read: `offered_labels` in each phase and `served_series` of each listener build from a commit. Such a run also sets `ENVOY_OBSERVATION_ADDR=127.0.0.1:0` on each generation of the listener's observation build (`tags: [envoy_observation_test]`); a `gauge_binding_expiry` run whose observer interposes in its listeners' NATS path names each listener generation's interposed address (`interposed_nats_url`). A run of `core` alone does none of these. |
| `builds` | required | Each program under test ("Builds"). |
| `programs` | required for `load` | Each program the run starts and each of its process generations ("Programs and their identities"). |
| `session_assignment` | required for `load` | The share of the profile's simulated sessions that registers with each listener replica, by `machine_id`. The shares add up to 1, and each names a listener that is not an edge listener; otherwise a session has no replica, and the run is refused. A session's place among the shares is its number times the golden ratio's conjugate, modulo 1, so it keeps its listener at every scale, and each listener's share holds within a few sessions. Every session registers at its replica's own address, never through a balancer, so it moves only at an event that moves it. |
| `observer_server` | `nats-0` | The NATS server that the harness's stream reader, taps and observers connect to. An event that kills it is refused. |
| `seed` | required | The seed of the run's own draws: the order in which a replay sends its corpus, which of its deliveries `foreign_secret` signs, and each answer of a session whose policy has shares. The profile's load is the same at every seed, which only names its publications (`profile-<seed>-<n>`) and stands in the text of its API sends. A run with no seed is refused. |
| `phases` | required for `load` | The phases, in order ("Phases"). |
| `dispatch` | `on` | `off` runs no Dispatch. It is refused while any phase's question-map rate is above 0. |
| `corpus` | none | The corpus a replay sends: `name` and `manifest_sha256`. A manifest that this repository does not commit is refused. The driver reads `gs://<bucket>/in/<folder>/envoy-harness/corpus/<name>/manifest.json`, refuses a manifest whose SHA-256 differs, and refuses each staged file that differs from the manifest, one of a larger size before it reads it. |
| `audit` | none | The audit connections of the API audit tally ("The API audit record"): `pending_limits` (`msgs` and `bytes` of each audit subscription) and `nojs` (`true` adds the account `NOJS` and its user `harness-nojs`). A run with `audit` is the audit run; a run without it has no subscriber to `$JS.EVENT.ADVISORY.API`. |
| `rule_overrides` | `[]` | Alert rules of the rules file replaced for this run: each entry names an `alert` and gives its `expr`, its `for`, or both. The record names each override. |
| `settle` | required for `load` | `bound`: the longest the run waits, after a phase or an event, for the work it waits on. |
| `knobs` | `{}` | Settings that exist for one control each ("Knobs"). A knob that "Knobs" does not list is refused, since nothing reads it. |
| `nats` | `memory: 32Gi` | `memory`: each NATS container's memory request and limit, a whole number of `Mi` or `Gi`, under which its server runs with the clustered hub's `GOMEMLIMIT` ("Where a run runs"). Below production's `32Gi` is refused. More is refused unless `sized_from` names the run whose cgroup peak it is sized from (`run`) and that peak in bytes (`cgroup_peak_bytes`, a NATS server's `peak_memory_bytes` in that run's record); `sized_from` beside `32Gi` is refused. No committed run file sets it. `store_gib: 265`: the size in GiB of each server's store volume, which sets the volume's rates ("Where a run runs"). Below 265 is refused unless `store_below_production: true` stands beside it, which is refused beside 265 or more. The short runs alone set it, since nobody compares their numbers. |
| `expect_fail` | `[]` | For a control: the exact clause ids that must fail, with each aggregate clause they fail. Each is a clause that the run's `variant` requires of a check in `checks`; any other is refused. Every other clause of the check must pass. |
| `must_pass` | `false` | For a control that a correct harness passes: every clause of its check must pass. Refused beside a non-empty `expect_fail`. |

### Builds

Each entry of `builds` is one program under test.
A run holds one entry for each program it starts, and may hold one more for each pair of a program and a drive that starts that program for itself (`driveStarts` in `drives.go`).

| Field | Default | What it sets |
| --- | --- | --- |
| `program` | required | The program: `listener`, `dispatch` or `probe`, built from its main package under `cmd/` (`cmd/listener`, `cmd/dispatch`, `cmd/envoy-probe`); an image carries it as `usr/local/bin/envoy-<program>`. A build of any other program is refused (`BuildSpec.Validate`). |
| `drive` | none | The drive event that alone starts this build, for a process of its own beside the run's (`takeover_stalled_handback` starts two of `dispatch`, and `held_first_delivery_mention` one of `dispatch` and one of `listener`). The run's own programs always run the entry without one, and so does a drive that the run gives no build. Refused where the drive starts no such program or no phase names it. |
| `commit` | one of `commit` and `digest` | A commit to build from: `bun run gen:go`, then `go build -trimpath`, so the build's directory changes no recorded hash. `head` is resolved by the render to `-harness-commit`. `merge` is resolved by the render to `-merge-commit`, so a run builds a commit that the harness's own does not hold, such as a later merge into `main`; a render refuses `merge` with no `-merge-commit`, and a `-merge-commit` that no build asks for. `baseline` is resolved by the render before submission, never by the worker: the commit `git merge-base origin/main <harness commit>` while that commit lacks `packages/envoy/cmd/listener/testdata/served-series.txt` (the delivery change adds it), else the first parent of the oldest first-parent commit of `origin/main` that holds that file. The record keeps the resolved commit. |
| `digest` | one of `commit` and `digest` | An image digest, fetched with `crane export`. |
| `settings` | `{}` | Environment settings of the program, by name. A run file sets only the settings listed here, and every other name is refused, naming it. A listener build sets `ENVOY_CONSUMER_NAMES`, `ENVOY_OIDC_AUDIENCE`, `ENVOY_OIDC_ISSUER`, `ENVOY_SESSION_GONE_HORIZON` and `ENVOY_SESSION_REAP_INTERVAL`; a probe build sets `ENVOY_PROBE_INTERVAL` and `ENVOY_PROBE_RECEIPT_BOUND`, each a positive duration; a Dispatch build sets none. The driver decides the settings that name a resource of the run (`programSettings` in `workload.go`; for the probe, "The probe"), so a run reaches no database, no NATS and no secrets broker but its own. An edge listener takes no identity, so an edge generation gets none of its build's settings that `edgeRefuses` names, such as `ENVOY_OIDC_ISSUER`; a setting that reaches no generation of its build is refused. In a run that holds `held_first_delivery_mention` the driver makes the identity, so both `ENVOY_OIDC_*` settings are refused. No secret goes here: the driver makes each secret a run needs and puts it only in its processes' environment, and a setting that carries a credential, by its name or its value, is refused. |
| `tags` | `[]` | Go build tags (`envoyharnessdrop`, `envoyharnessfault`, `envoy_observation_test`), one tag in each entry; an entry that is not one build tag is refused. `envoyharnessdrop` is refused outside the listener build of a `drop_after_storage` run, and `envoyharnessfault` outside the listener build of a `count_at_send` run. The probe's `envoy_observation_test` build serves its control on `ENVOY_PROBE_CONTROL_ADDR`, which the driver sets for that build alone. The listener's serves its control on `ENVOY_OBSERVATION_ADDR`, which the driver sets to `127.0.0.1:0` on each generation of that build alone, and only in a run that selects an observer other than `core`; every other listener build refuses the setting at its start, and no listener inherits it from the harness's own environment. |
| `ldflags` | `[]` | Extra linker flags. |
| `flags` | `{}` | Test build flags by name (such as the listener's `maxWindowBuild`, `roleKeepWindowBuild` and `presenceIntervalBuild`, and Dispatch's `headWriteMaxDeliveriesBuild`), each passed as `-X` at its linker path in the code at the build's commit. |
| `controls` | `[]` | Patches under `controls/`, applied with `git apply` to the build's checkout before it is built. |
| `before_counters` | `false` | `true` marks a build before the delivery change (`main` at `9c715778` among them). |

The driver sets `ENVOY_RELAY_LOG=1`, which turns on the delivery change's relay log records, for every listener, and no field turns it off; a build before that change reads no such setting.

`tags`, `ldflags`, `flags` and `controls` need a build from a commit, and are refused beside a `digest`.

After generation, the builder restores tracked files to the requested commit and keeps untracked generated output.
It applies the build's control patches after that restore, so a control still changes the program.
A build without controls keeps its clean Go VCS stamp; a control build remains modified by design.
None of the committed control patches changes a generator input.

### Phases

| Field | Default | What it sets |
| --- | --- | --- |
| `name` | required | The phase's name in the record. |
| `profile` | required | A version of the profiles file. |
| `scale` | `"1"` | `"1"`, `"10"` (the ten-times rule), `fanout` or `topics` (the two stress profiles). Refused beside `steps`. |
| `steps` | none | The stepped schedule: the multiples of the one-times profile, one step each. R4's runs use `[1, 2, 4, 6, 8, 10]`. |
| `step_duration` | required with `steps` | Each step's duration after its ramp. |
| `axes` | `{}` | A multiplier for each axis, by the axis's name. The render plans each multiplied phase and refuses one that misses its target or moves another axis beyond 20%, naming the axes and the planned and target numbers. Its refusal also tries nearby factors and names one that holds; it does not claim an exact maximum. The allocation factors for a doubled axis are below ("The axes and their measures"). Two axes that set the stores of one family are refused together, since one would overwrite the other: `stored_per_s_by_family` and `recipients_per_message_by_kind` set every family's, `webhook_deliveries_per_s` GitHub's, `session_starts_and_ends_per_min` at 2 the resume family's, and `role_sends_per_s` under 1 the agent and kept families'. |
| `ramp` | `0s` | The time from the start of the phase's schedule to its steady window. A step first starts its sessions and binds its roles (`prepared_at` in the record), and its schedule's clock starts once they all have (`started_at`). Offered rates rise linearly from zero to the profile's rate during the ramp, each stored family and each webhook event on its own, with half-rate integrated warmup. The kept-role sends start with the steady window, because each one claims a role that its session then holds. That warmup consumes none of the steady window's planned counts or burst. |
| `duration` | required without `steps` | The steady window's length: offered load is measured from the ramp's end (`ramp_end_at`) to the end of the schedule (`ended_at`; later where the step's last event outlasts it), before the settle. |
| `replay_rate_per_s` | none | Replays the run's corpus at this rate in place of the profile's webhook axis and its webhook-caused stores for the phase. |
| `events` | `[]` | Events of the catalogue, each `{event: <name>, at: <time from the phase's start>, <parameters>}`. An event the catalogues lack is refused. |
| `fault` | none | One planted fault of the catalogue, `{fault: <name>, <parameters>}`, over the phase's first step. A fault with no maker is refused. The driver arms it once the step's sessions have started and its roles are bound, before the schedule's clock starts; keeps it in effect through the ramp, the measured window and the settle; and removes it only after the comparison cut of the transcripts. The fault's record holds those times in `boundaries`: `armed_at`, `measured_from` (the ramp's end), `workload_stopped_at` (the schedule's end), `settled_at`, `comparison_cut_at` and `removed_at`. The stored messages, the transcripts and the raw `/metrics` snapshots it compares are all of that one window. |

A load run's deadline holds, beside its 30-minute build allowance (`DefaultLoadBuildAllowance`) and its phases, for each step the 10 seconds it waits for its last answers after its schedule (`loadDrainBound`) and the settle bound; the waits of each scheduled event and of each phase's planted fault; and the time its session driver takes before each step's clock (`startAllowance`): the sessions the driver starts or registers again for the step, at the driver's stated rate, rounded up to the second, and the longest the driver then waits before the clock.
The listener's driver starts only the sessions a step adds to the step before, since the schedule numbers a step's sessions from 0 and the step carries the rest, across phases too, and it waits for nothing.
Its rate is 15 sessions a second (`listenerStartsPerSecond`), the slowest step of run `start-rate-261225-055814-5f5e`: its two-times step started 2,169 sessions in 137 seconds beside the one-times step's 2,169, from `prepared_at` to `started_at`, since each start waits on a registration and the live sessions' keep-alive registrations slow those down.
A step runs its events one after another, so each event's waits push back the events after it and the step's end, but not the load, which runs beside them ("The load and the events").
Each kind declares its waits beside its maker, as `RegisterEventMaker` takes them: each wait bounded by the settle bound, the drive bound (the settle bound, at least 30 seconds), one of its parameters or a fixed bound of its own, as often as its longest path makes it.
A kind declares no single request's own timeout or retries, which a path makes once per session, message, server or request, so that their sum bounds nothing a run waits for when its requests are answered, and no wait bounded only by the step's context, such as a process's exit, a node control call or a stream drain: the deadline holds neither.
The render adds the 300-second deadline reserve and the pod start margin.
The pod start margin is 2 minutes (`PodStartMargin`): the pod's limit counts from the pod's start, before its volumes are attached and its image is pulled, and the driver can read only its container's start.
So an attempt's deadline is the pod's limit counted from the container's start, less that margin.
A step that ends before its clock writes no phase, since nothing of it was measured.

### Knobs

Most knobs plant a control; `drop_concurrency` sets the stop measure and `session_plugins` states a run's offered plugin versions.
The run file names each knob and the record keeps it.

| Knob | Value | What it does | Control |
| --- | --- | --- | --- |
| `reads_skew` | duration | Delays the start of one server's step reads. | `runs/controls/h-v-memory-skew.yaml` (`6s`) |
| `reads_response_delay` | duration | Holds the response of each `/jsz` page after the first on one server, including its empty terminal page. | `runs/controls/memory-late-response.yaml` (`6s`) |
| `audit_pending_limit` | messages | Sets each audit subscription's pending message limit. The control also sets `audit.pending_limits.bytes` to `256`, above its three drain markers' combined size and below an API advisory's size, so drops do not depend on handler speed. | `runs/controls/audit-pending-limit.yaml` |
| `audit_skip_readiness` | `true` | Connects to the first server without a subscription, reads each server's `/subsz` once and makes the first `/varz` reads, then subscribes: the record holds that server's `/subsz` answers, which do not list the connection yet. | `runs/controls/audit-skip-readiness.yaml` |
| `foreign_secret` | count | Signs that many replayed deliveries with a secret other than the run's. | `runs/h-v-replay.yaml` (`1`) |
| `handback_proxy` | `stalling` or `reading` | The proxy of `takeover_stalled_handback`. `stalling`, the default, stops reading the client's socket; `reading` reads the bytes, holds them, and forwards them once the standby took over. A drive whose proxy does not do so ends the run; one behind `reading` finishes, and its record of the bytes gone from the client's send queue fails `drives.handback`. | `runs/controls/h-v-drive-events-reading-proxy.yaml` |
| `drop_concurrency` | an integer from 1 to 64 | Sets how many of the sessions a step drops stop at once ("The session driver"). The default is 4, the run's session concurrency. | none: the stop measure on the one-times cluster runs it at `4` and at `32` |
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
| `argv` | The command and its arguments. An argument that carries a credential is refused, by its own text or by the flag before it (`--password <value>`). |
| `env` | The command's environment. A value may name `$RUN`, the attempt's working directory, and `$LEGION_TEST_PG_DSN`, the connection string of the Job's own Postgres, which the Job sets inside the pod. The driver expands those two names and no other, and the record keeps each value as written, never the expanded string. A variable named `LEGION_TEST_PG_DSN` is refused, since the driver sets it, and so is one that carries a credential, by its name or its value. |
| `max_duration` | The bound of the build, the setup and the command together. The render adds the 300-second deadline reserve, which includes the 120-second finalization bound, and the 2-minute pod start margin. |
| `expected_artifacts` | The files under `$RUN` that the command must write. Each is stored and cited by its object, size, SHA-256 and generation. |
| `mode` | `normal`, `capture`, `native_control` or `input_copy`, recorded so that a real failing exit of a control is kept and matched, never relabelled a success. |

The record keeps the child's actual exit code or signal and every artifact.
A missing artifact, a failing child or a failed finalizer never reads as a success, and a successful exit with no artifact is not one.
The attempt's `status` says whether the attempt finished and stored its evidence; it is not the test's verdict.
`execution` in the record holds the executor; for an external test also the `external_test` descriptor (with `max_duration_s`), the child's `instance_id`, whose output is in `process_output`, its `exit` (code, signal, `timed_out` and times), each stored artifact, each path in `missing_artifacts`, each binary's SHA-256 under `binaries`, and `extension`, an object of the side that registered the executor.
The descriptor is recorded before observer preparation, builds and setup, so an early failure retains the command and environment as written.
If setup or the build fails before the external command starts, `instance_id` and `exit` are `null`; the record never invents a command start or exit.
Observer preparation, target builds, private Postgres setup and the command share the attempt's work deadline.
That deadline is 300 seconds before the attempt's deadline.
No preparation step starts after it, and cooperative work already running receives cancellation then.
Preparation interrupted by that deadline writes `cut_short` with its failures and `load_offered: false`.
Finalization stops every child the setup started.
Caller cancellation or a preparation failure before the work deadline writes `failed`.
Another side may register an executor that calls the same primitive.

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
- **`inbox_prefix`**, the generation's reply inbox prefix, which its grant and the observer's tap hold.
  The harness passes it as `ENVOY_INBOX_PREFIX` to a listener and `DISPATCH_NATS_INBOX_PREFIX` to Dispatch, for a build that reads them; at the head neither program reads either, so a non-edge listener's and Dispatch's connections keep nats.go's own `_INBOX.` inboxes.
  An edge generation gets a fresh machine id and the grant-compatible inbox prefix family of the edge, and the record keeps the prefix it actually used.
- **`nats_user`**, a NATS user of its own with its program's grants (the `natsgrant` sets `Listener`, `Edge`, `Dispatch` and `Session`).
  A measured generation without a user of its own is refused.

The harness's own observers have users and inbox prefixes of their own, apart from every measured program.
In a run that selects an observer other than `core`, the observer connection connects as `harness-observer` with the inbox prefix `_OBSERVER`, inside which no generation's `inbox_prefix` may lie ("The observer driver handle").
The record's program map (`programs` in `results.json`) gives each generation's identities, its account, whether it is measured, its build, its process id, its start and end, its connection names (`connection_names`), and, where side B reads it, the relay log's process id.
A measured generation's connection names are those of its NATS user's connections, open or closed, in each server's `/connz`, read once the first generations are ready and again at the end of the run.
In a `gauge_binding_expiry` run whose observer interposed in a listener generation's NATS path, that generation's row also names the NATS URL it started with, its user and password left out (`interposed_nats_url`).
The observer connection, once an observer opens it, has a row of its own: program `observer`, not measured, no build, its user, inbox prefix and connection name, the harness's process id, and when it opened and closed.
A process that a drive starts for itself has a row too: not measured, with that drive's name (`drive`), and no process summary counts it.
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

The build's `settings`, the probe's timing alone, come before them, and `HOME` is a directory of the generation's own under the work directory, as for every program; no setting of a listener or of Dispatch reaches the probe.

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
| `ENVOY` | yes | every measured program's users, the simulated sessions' users and the harness's own users; in a run with an observer other than `core`, `harness-observer` subscribes the JetStream API, the acknowledgements, the consumer advisories, each generation's inbox and its own, and publishes JetStream API reads alone |
| `AUDIT` | no | `harness-audit`; it imports `$JS.EVENT.ADVISORY.API` from every other account, each under a subject prefix of that account's name |
| `SYS` | no; the `system_account` | `harness-sys`, for `$SYS.REQ.SERVER.<id>.VARZ` |
| `NOJS` | no | `harness-nojs`; only in a run with `audit.nojs: true` |

Each account but `AUDIT` exports `$JS.EVENT.ADVISORY.API` to `AUDIT`.

## The NATS cluster and its values file

`packages/envoy` holds one NATS chart archive, `infra/internal/natschart/nats-2.15.1.tgz`, which the infra code embeds and tests.
`nats/render.sh` checks that archive's SHA-256, runs `helm template` with `nats/values.yaml` (three servers, JetStream with three replicas of each stream, `prof_port`, the monitor port, `max_payload`, the account consumer limit, and the accounts above), and the chart's `nats.conf` is committed as `nats/nats.conf.tmpl`.
The template's header names the archive's version and SHA-256; each run records them (`cluster.chart_archive`), and `job.chart-once` fails a record that names another path or SHA-256.
Each `loadgen envoy-node` fills its server's name, loopback ports, routes and store directory into that template, and supervises its server: it kills, stops, continues, starts and reloads it, and reads R4's container files, its container's `memory.max` and `memory.events`, and the `GOMEMLIMIT` of its server's `/proc/<pid>/environ`.

Other work that changes the cluster (a NATS exporter, a file store, more accounts) changes `nats/values.yaml`, runs `nats/render.sh` and commits the new `nats/nats.conf.tmpl`.
`loadtest/cluster/cluster.test.sh` part `render` holds the committed render equal to a fresh one, and checks that `nats/render.sh` refuses a changed archive.

## The session driver

`Sessions` (`sessions.go`) is the one interface through which the workload and the events reach sessions.
It starts and stops a session, follows topics, sends a direct, role or topic message, and sets each session's answer policy (`AnswerPolicy`): settling, a share for each of `received`, `progress`, `done` and `nak`, slow (one receipt each 10 seconds), absent or silent.

A settling session (`Settles`) answers each frame `received` as it arrives and then `done`, as the shipped client does (`packages/envoy-client/src/consumer-delivery.ts`).
The listener acknowledges a message only on `done`, so it delivers a message to a session that never answers `done` again and again until the run ends.
A session with shares answers each frame with one word, drawn at those shares from the run's seed; a policy that settles and has a share is refused.
Slow delays a frame's first answer, and absent and silent leave out every answer, whichever of the two forms the policy has.
A slow session has each frame as it arrives (`ReceivedAt`), and answers its messages in turn, the first answer to each no sooner than 10 seconds after its last answer.
The listener sends a message again that waits longer than 3 seconds for its receipt, so a slow session can read a frame of a message it has answered; that frame takes no turn of its own.

Each session writes a transcript: each frame with its stored sequence, its time, its `Envoy-Delivered`, `Envoy-Gap` and `Envoy-Stored-At` headers and its reply subject; each registration answer with the listener that gave it and its `gap`; and each reply it sent.
A frame's `AnswerWord`, `AnsweredAt` and `AnswerErr` are its last answer, so `done` for a settling session.
Its `EventID` is the event id of the envelope that the frame itself carried.
Its `ReceiptAt` is when a settling session answered `received`, and `null` for any other frame and for one whose `received` could not be sent.
`AnswerErr` names each word that could not be sent; a settling session sends `done` after a `received` that failed, as the shipped client does.
A gap notice counts once as the client reads it: an answer's gap and the next frame's gap for the same resume point are one notice.

`sessions_listener.go` is the one implementation, on `loadtest/listenerclient`: each simulated session has its own NATS connection and its assigned listener.
Each session has a client instance id, minted at its start (its first delivery epoch) and kept by a move.
Its registrations and its role claims (`POST /v1/roles/set`) name it, and each registration's transcript keeps it (`ClientInstanceID`) beside the delivery epoch it named (`DeliveryEpoch`).

A session ends as production's stop does.
It hands back each role it holds, as an unsubscribe of that role's one topic (`POST /v1/interests/unsubscribe`).
It then deletes its session (`DELETE /v1/sessions/<id>?client_instance_id=<instance>`) and closes its connection.
Each call names its client instance.
The listener deletes only a session its own cache holds, and only where the recorded instance is the one the delete names.
A step's drops, the profile's churn, `clean_stop` and `new_delivery_epoch` are stops.
A planted kill, a silenced session and the run's end are not.
An unsubscribe of all of a session's topics never stands for a session end.
The one the harness sends is the interest removal of the drive `interest_registration`, a case of its own.
A hand-back the listener refuses is recorded and does not fail the stop, since the shipped client logs one and goes on to its delete.
A hand-back that gets no answer, or a delete that is refused or gets none, fails the stop; the connection still closes.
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
A session's own keep-alive registration also holds `KeepAlive: true` and `KeepAliveLagMS`, how many milliseconds after the keep-alive came due its request was sent, a registration pause or a topic change it waited out included; a registration of any other kind holds neither.
The period begins before the step's preparation and ends at its end snapshot, after the settle when the step completes; it includes no records from the previous step.
Registration and session-lifecycle comparisons read the whole-run ledger below, so registrations between a phase's snapshot and the next period's reset remain included.
Delivery comparisons read the phase transcripts, never an event's session-scoped copy.
Transcript members keep the Go types' serialized names, such as `SessionID`, `ListenerInstance`, `At` and `ReceivedAt`.
A transcript slice with no records can be `null`, and a registration's `Topics` can be `null`.

Sessions carry across the steps and phases of a run.
A step starts the sessions its schedule adds and stops the ones it drops, at most `drop_concurrency` at a time ("Knobs"), and every drop's stop ends before its window begins, so no window counts one among its session ends.
A dropped session follows nothing before it stops, because the listener keeps a stopped session's row: its topics would make it a recipient of the next step's messages, and the listener would report wakes for it.
Each phase's record gives how its step came by its sessions under `sessions`: `carried` from the step before, `started` before its schedule's clock, `dropped`, and `drops_started_at` and `drops_ended_at`.
The same seed gives the same carried population, since each step's sessions are its schedule's and its listener assignment depends on no population.
After its measurement window, a step releases the role claims of its own schedule and confirms their vacancy before the next population is prepared ("The axes and their measures").
The next step is refused if it drops a role still held then, as one that an event bound, or that role's holder.
The run's end closes every session's connection and stops none: it hands back no role and deletes no session, since the cluster ends with the Job.
Each session's own registration is a keep-alive, sent only after 1.5 of its schedule's intervals with no registration, so a session its schedule registers on time sends none and the schedule's registrations alone make `registrations_per_s`.
That holds while 1.5 intervals are at most the listener's live window less one plugin heartbeat, 300 − 90 = 210 seconds, both read from `internal/contracts` (`SessionLiveWindow`, which the listener's `ENVOY_SESSION_LIVE_WINDOW` default is, and `SessionHeartbeat`, generated from the plugin's `SESSION_HEARTBEAT_MS`).
Past that bound, as in a phase that multiplies `live_sessions` alone, the session sends the plugin's heartbeat every 90 seconds instead, as a real session does, and stays live through a missed one.
So the one-times profile's keep-alive, about 148 seconds, stays, and the two-times and ten-times `live_sessions` phases send the heartbeat.
A session whose registration the listener did not accept registers again 20 to 40 seconds later, and again until one is accepted, as the plugin does after a refused heartbeat; each of those is a keep-alive in the record.
Without it a session would lapse after two or three refusals in a row, where a real one lapses only after refusals that last the whole live window.
A keep-alive names the topics the session follows when it is sent, as the plugin's heartbeat does, so it changes no consumer filter.
A session's keep-alive and its topic change take turns, as the plugin's registrations do: each waits for the other's answer, so the listener takes them in the order the session made them, and a keep-alive never names topics the listener has not taken or ones a topic change has replaced.
Each phase's `offered` counts the keep-alives of its window in `keep_alives_per_s`, apart from `registrations_per_s` ("The axes and their measures").
While a step settles, a session that is still owed a message 10 seconds after the load ended registers one heartbeat, 90 seconds, after its last registration, as the plugin does, and keeps its own interval again once the settle ends.
A session that the listener relays nothing to until its next registration thus gets its message late, inside a settle of 120 seconds, where its keep-alive of 148 seconds could come after it; the message's time from storage to receipt still shows how late.
A keep-alive the listener refuses is a refusal of the system's like any other ("The load and the events").

### The load and the events

A step runs its load and its events beside each other (`RunScheduleOnSessions` in `load_schedule.go`), each from its own offset on the step's clock.
A slow answer therefore never delays the next send: it shows as a slow answer, not as less load.

Each load action starts at its time, whether or not earlier ones have been answered (`loadLane` in `load_lane.go`):

- A session's registrations and churn run one after another, in schedule order, since each changes the session.
  Another session's actions do not wait for them.

- A send waits only while its session, its role's holder or its sender is stopped and started again.

- Each service durable's fetches run one after another and are actions of their own, so a fetch that waits its 5 seconds holds up that durable alone.
  The harness makes them only for the durables it reads itself; a program under test reads its own, and the schedule plans none for it.
  Each step makes its own consumers for them, which start with `DeliverNew`, so they do not replay earlier steps' stores, and deletes them at its end.

- At most 2,048 actions run at once (`maxOutstandingActions`), 1.3 seconds of the provisional profile's rate at ten times.
  At that bound the next action waits; none is dropped.

- No action starts after the schedule's end.
  The step waits up to 10 seconds for those still running (`loadDrainBound`), and an action with no answer by then is a timeout of the system's.

A stub that answers each request in 50 ms, on 4 CPUs, showed that the harness itself carries ten times: 1,529 actions a second for 3 minutes, with 0.83 cores, a lag of 6.4 ms at p99, and at most 258 actions running.
The workload's HTTP client keeps a connection open for each action that can run; with Go's default of 2 for each host, the same run opened 73,605 connections and failed after 80 seconds.

Each phase's record says in `load` how its step kept the schedule:

| Field of `load` | What it holds |
| --- | --- |
| `steady` | for each axis a schedule sends, `planned`, what the schedule had due in the steady window, `sent`, what the harness sent in it, `accepted`, what the system accepted of that, and `expected_refusals`, what it refused as the schedule meant it to, all as totals; `fetches/<durable>` for the fetches of each service durable that the harness reads itself, and none for one that a program under test reads; and for `live_sessions` and `roles_held`, the schedule's number, the mean number the harness held (`sent`) and the mean number the listeners' own rows held (`accepted`) |
| `stored_by_family` | for each family, `profile`, the messages the profile asks for over the steady window, `stored`, the messages the stream stored in it, and `excused`, how many of the profile's an old build may leave out (below) |
| `control_wakes` | how many wakes the listeners stored in the steady window for messages of the harness's own, which `stored` leaves out; a wake with any other cause counts in `stored` |
| `refused` | how much of each axis the system refused over the whole schedule, by status: what an event explains, what nothing does, and, as `expected`, what the schedule meant to be refused, a send to a role that no session holds (404, or 409 for a connected-only one); a message of the burst is counted under its family |
| `refused_actions` | how many actions the system refused, by kind and status, apart in the same way: each `load_error` line of the step, a load action's or an event's own, and so also what no axis counts, a session's keep-alive (`keep_alive`) and the harness's read of a listener's rows (`row_read`); and each `expected` refusal, which has no such line |
| `not_served` | how much of an axis the whole schedule had for a route the build under test does not serve: the question map of a Dispatch build marked `before_counters` that has neither of its routes; the harness sent none of it, so it is in neither `sent` nor `accepted`, and the axis is in `short` |
| `short` | the axes sent more than 20% below their plan, or accepted more than 20% below it where an expected refusal counts as accepted, and the families stored short of their profile (below) |
| `load_point` | whether `short` is empty: a step that sent less than its schedule, whose system accepted less, or whose stream stored less, measured another load, so no check counts it as a point of that one |
| `lag` | how late each kind of action began, over the whole schedule |
| `waited` | the actions that waited for a free place (`bound`) and for their session's or durable's turn (`turn`) |
| `not_started` | the actions the schedule ended before |
| `crossed` | each action that started in another minute of the steady window than it was due in, or on the other side of one of the window's ends, with its kind (`action`), both times and how much of each axis it is (`axes`); absent where none did. `planned` counts it where it was due and `sent` where it started, so these rows explain each difference between the two in a step that sent every action |

**The accepted `live_sessions` and `roles_held` come from the listeners.**
At each 10-second sample, and at the window's end, the harness asks one running listener for its interest rows (`GET /v1/interests/`), each listener in turn.
It counts the sessions it runs whose row is not stopped and was last seen within the listener's live window, and the roles whose topic the row of such a session holds.
So a listener that lost rows shows a smaller number.
The session consumers in NATS would not show it, since a consumer outlives its session's row.
The listener answers from its copy in memory, so the read adds no load on NATS.
It costs the listener one JSON answer with every row it holds, by estimate 0.8 MB at one times and 8 MB at ten.
A read that gets no answer gives no number, so a window with none has 0 accepted.

**A step's stored families are set beside the profile, since the schedule alone does not show them.**
A family that the stream stored short of its profile by more than 20%, and by more than one message, makes the step no load point.
In a run with a build marked `before_counters`, what a program under test publishes by itself, such as its GitHub rate report of each minute, is `excused`: an old build may not publish it, and that says nothing of the load.
Where a phase replays a corpus, `profile` leaves out what the profile's own webhooks would have stored, since the replay runs in their place.

**A load point can store more than its profile, so a ten-times step is not exactly ten times.**
A family above its profile is recorded with both numbers and fails nothing.
The judge holds the number itself: a family's `stored` and its offered rate must be those of the messages that the phase's record holds on the family's subjects.
The listener adds messages of the `legion` family by itself: when it already holds back 64 copies for one session's consumer (`deferral_cap`), it reports a wake for each further copy it cannot hold.
It also reports one for a message to a session that an event took away.
In rehearsals of the stepped schedule the stored `legion` messages passed the plan by 16% at six times, 24% at eight and 28% at ten; at one times the listener reported no such wake.

**A refusal by the system is a result, so a run goes on after it.**
A load action that got no answer in time, lost its connection, found no responder or was answered a 5xx is counted in `refused` and `refused_actions`, and its `load_error` line keeps its status, its times and the event that explains it, if one does.
Where that action's HTTP call got a connection, the line's `connection` says what the call did with it: the client's `local_port`, whether the connection was `reused` (it came from the client's pool), whether it `carried_request` (an earlier request went out on it), `idle_ms` (how long it had waited in the pool, `null` for a new one), `request_written` (the socket took the whole request) and `first_response_byte_at` (`null` where no answer began).
A call that the client's own limit ended has the same fields in its `error` text alone.
They explain a refusal and never excuse one.
A 404 for a message to a session, or to the role it holds, counts the same where the system refused each registration the session made at that time: the session lapsed because of those refusals.
A refused registration stays in `registration_transcripts` with its status, and the judge looks for the transcript of each such `load_error` line.
The judge holds each registration to the topics that its session follows, and leaves out a refused one only where all of this is so:
- its `load_error` line names an event, a drive or a planted fault that ran at the time of the call. In the stepped schedule, in a phase with no event and no fault, a line that names none is enough, where `refused_actions` counts the refusal as `unexplained`: that schedule goes past what the system may serve, so a refusal is a result there;
- the session's next follow asks for the same topics and was accepted;
- its phase lists no lost and no undecided delivery to that session.

So a session that was refused after a stop and never came back fails the run.
A keep-alive that the listener did not accept counts in `refused_actions` whatever its status, and ends no run; its line names its session and its listener.
One that the harness ended itself, because it stopped or disconnected the session during the call, is no refusal: it counts nowhere and has no line, and its transcript keeps the status 0.
The judge accepts such a transcript only right before that stop, or in a phase whose event or fault disconnects sessions, and looks for the line of every other keep-alive that was not accepted.
A step counts those from the last step's record to its own, so the few between two steps are the later step's, and none is counted after the last step's record, when the load has ended.
An action that depends on a refused one is not made: the claim of a role whose kept send was refused, and a Slack retry whose original was refused.
It counts as refused and not as sent; its line keeps the refused action's status and names that action in `cause`, and an event that explains the cause explains it too.
The step runs its whole time, does its reads, and the next step starts.
A consumer sample the cluster did not answer whole within its bound, and a step's read that was late or missing, are recorded in the same way: the sample in `consumer_reads.missed`, the read in the step's `failures`, with its server and how long it took.
A run still ends where the harness is at fault: any other 4xx the run did not plan, but a keep-alive's, an answer it cannot read, an action it cannot make, or evidence it cannot store.
It also ends where a member of what it measures is missing: a process it started that no sample measures, a stream that the cluster names no more, or a bucket that a step's last read lacks, or its first read where the bucket is older than the step.

The checks are as strict as if the run had ended there.
Outside the stepped schedule each check has a `refusals` clause, which fails on one refusal that no event explains, whichever action or keep-alive it refused, one missed sample or one step whose reads were not whole.
In a run that replays a corpus it also fails on one replayed delivery that the listener refused or did not answer, but for a `foreign_secret` delivery answered 401.
The judge gives that clause itself, for both sides' checks (`refusalsVerdict`), as it gives each check's `not-served` clause (`notServedVerdict`).
`h-v-memory` and `h-v-api-audit` run the stepped schedule, past what the system may serve, so they judge which steps are load points instead.
Their `not-served` clause says in its detail how many refusals of each step no event explains, by kind and status.

`memory.points` counts only steps that are load points, and passes with five or more of them, one at one time and one at ten times.
A step whose record leaves out an axis or a family of its profile, or that offered another load, is no load point.
`events.counts` and `production.counts` fail on a phase that is none, or whose record holds no `load` or no `stored_by_family`; `audit.same-schedule` fails on a phase whose `load` says it is none.
It compares the run's seed, builds, programs, sessions, NATS memory and steps with those of `h-v-memory.yaml`. It does not compare the size of their store volumes.

The events, the store faults' acts and the drives run one after another in a lane of their own, while load goes on.
So a maker relies on nothing standing still (`load_events.go`):

- **It holds the sessions it changes** (`EventContext.hold`): their registrations, churn and kept-role claims wait until it releases them, with the lag recorded.
  Sends still reach them, except while the event has a session stopped.
  A `keep_claim` timeout whose holder session an event held past its completion deadline counts against that event.

- **It takes only messages it marked.**
  A load message to the same session can be stored at any moment, so a maker puts a text of its own in what it sends and looks for that text.

- **It says when it takes a service away** (`EventContext.away`), and when it has seen the service back.
  A load action fails where its call has no answer, or an answer that is not a 2xx, a webhook's among them.
  One that overlaps that window, at a program that the event touches, and fails for a reason the event explains counts against the event, and never ends the step.
  Its `load_error` line keeps its status, the event's name and the program that the action called last (`program`: `listener`, `dispatch` or `nats`, with the listener's generation in `listener`).
  The event's record counts such actions in `load_errors`, by kind and status.

- **An event excuses only the programs it touches**: the one it takes away, those that depend on it, and the one that takes over its work.
  Every program depends on NATS, so a killed NATS server excuses a failure at any of them.
  A killed or restarted listener excuses the failures at that listener.
  It also excuses those at a listener that takes over its sessions, whose registrations all come at once, but they are failures of the hand-over: the `load_error` line says `hand_over`, and the event's record counts them in `hand_over_errors` and not in `load_errors`.
  A failure at any other listener, at Dispatch or at NATS while a listener is away is unexplained.
  The load's one request to Dispatch, the question map, calls no listener, so no 503 of Dispatch is one of a listener that is away.
  A publish that failed this way may still have been stored, so a loss is judged from what the stream stored alone.
  The harness's own HTTP client closes a connection that is idle for 5 seconds (`clientIdleLimit`), because a listener closes a connection that has carried no request after 10, its header limit, and one at `22a9041a` or `9c715778` closes any idle one after 60.
  The client's pool holds connections that carried no request: a burst of calls dials more than it uses.
  Go's client does not send again a POST that it lost to such a close, so a longer limit would record a `connection_reset` that the harness caused.
  Each request to NATS ends within a limit of its own, 5 seconds where its caller sets no other (`requests.go`), so an answer that a killed server took with it is a `timeout` and not a wait to the run's end.
  The run's work context therefore shows no deadline: nats.go puts its own limit only on a context that shows none.
  Every other request has a limit of its own too, and its error names the request: 10 seconds for a connection or a statement to PostgreSQL, 30 seconds for a command to a node and for a server to load the configuration that a reload names, 2 minutes for one try at the store, 5 minutes for the Prometheus archive, and at most 10 seconds for each other HTTP request.
  The read of the stream's last sequence before a step's drain asks again through an outage, for the settle bound at most.

- **It moves its sessions at once.**
  `reconnect_all`, `kill_delivering_replica` and `rolling_restart` give each move a goroutine of its own and release them together, so no session waits for another in the harness, as clients whose connection broke do not.
  `most_registrations_in_flight` is the most of their registrations that were sent and not yet answered at one moment.
  The judge works it out again from the transcripts, and `events.timings` fails where it is fewer than half of the sessions that the event moves.
  A move whose connection fails is tried again until the settle bound.
  A registration that the system refuses is kept as a `load_error`, and its session registers again after the wait of a refused registration.

| Events that open a window | Load errors they explain |
| --- | --- |
| `kill_nats_server`, from when it moves the stream's leadership, `resend_in_process`, `webhook_replay_in_process` | at any program, a refused or reset connection, a timeout, no responder, a moved consumer leader, or a 503 or 504 |
| `kill_delivering_replica`, `rolling_restart`, from just before the signal, once the processes are sampled | the same failures at the listener it takes away, and, apart as `hand_over_errors`, at a listener that takes over its sessions |
| `reconnect_all`, from when its sessions start to reconnect until each is registered again | a registration of one of its sessions with a refused or reset connection, a timeout, no responder, a moved consumer leader, or a 503 or 504 |
| `revoke_credential` | a refusal of a registration, a keep-alive or a churn of a session it revoked |
| `role_lane_refused_revoked` | a refusal of a message or a role send |
| each event that reloads the NATS authorization, while a server reloads | an action that found no responder, a refusal that says so, a registration or keep-alive refused with `consumer_error`, the listener's answer where its consumer call failed, or a webhook answered 503 `service unavailable`, the answer where the listener could not store it: only the listener's log gives the cause of those two. A 503 that names the listener's own body budget is the listener's |
| each event that holds a session's turn (`EventContext.hold`) | a `keep_claim` timeout whose holder session that event held across its completion deadline |

The run's NATS users are static, so an event that changes a grant reloads each server, and a reloading server answers "no responders" for an instant.
Production admits its clients through an auth callout and reloads no server for one, so these errors are the harness's and never production's.
The event's record holds each such reload in `harness_reloads`, with its `started_at` and `ended_at`, beside the `load_errors` it explains.

The window closes at the event's own waits at the latest (`eventWaitTime`).
The window of `resend_in_process` and `webhook_replay_in_process` closes when the notification stream accepts a message again.
Each of the two then waits, within the same bound, until the cluster's meta group and every stream that the run knows has a leader that heard from each replica since the servers went on, and fails with the name of one that has none.
A server refuses each read while it sees no leader of the meta group, also of a stream that another server leads.
A server that led when it was stopped still answers as the leader for a moment when it goes on, and NATS calls a replica current until 10 seconds after its leader last heard from it, so the wait takes no older contact as a sign.

## The event catalogue

Each name between the two markers below is an event, a planted fault or a drive event of side A.
Each has a maker in `events.go`, `faults.go` or `drives.go`, and a record field in `testdata/results-v1.schema.json`: `events.<name>`, `faults.<name>` or `drives.<name>`.
`TestEveryEventOfTheCatalogueHasAMakerAndARecord` reads the names between the markers.
An event names the evidence outside the program under test that shows it happened.
**An event is `made` only once its maker has seen that effect**, and is `failed` with what it did not see otherwise.
A maker that would act on no session, no replica or no request fails too.
A session that reads its messages at once is, for `slow_recipients`, `absent_recipients`, `revoke_credential` and `count_at_send`, one whose messages a listener relays, so a session that stopped counts again from the second registration after it; `sessions_left_out` says how many sessions the maker left out for that.
Where a session stops on one listener and starts on another within milliseconds, the first one's late delete can take the new consumer away, and the listener relays the session's messages again only from its next registration.
`events.timings` works the effect of `slow_recipients`, `absent_recipients`, `rolling_restart`, `kill_nats_server` and `revoke_credential` out again, from the record's evidence and its transcripts.
It works out each path's last message to a revoked session and the first one that the session missed from the frames and the event's `sent_on_paths`, which names the path of each message, and it shares no function with the driver for that, so a fault in the driver cannot make both sides agree on a wrong time.
It fails an event whose record does not show what made its time meaningful: a message that waited for each session (`reconnect_all`, `kill_delivering_replica`), the killed server as the stream's leader at the kill (`kill_nats_server`), or a cut on each path (`revoke_credential`).
It takes the size of each event from the committed run file, never from the event's record: how many sessions its `share` or `sessions` is of those that ran then, how many messages it stores, which server or machine it ends, how long a server is down, and when it begins.
`events.count-at-send` takes the number of absent recipients from the run file's `absent_share` in the same way.

An event that stores messages for sessions marks them as control messages (`harnessdrop.ControlMarker`).
A listener that cannot hand such a message to its session stores a wake for it, `legion.wake.agent.<session>.<message key>` by its dedupe key.
The tracker marks that wake as a control message too, so neither is offered load.
They stay out of the offered load and of the phase's storage-to-receipt times, and stay in its counts, so a lost one is counted as lost.
`own_messages` in the event's record sums them up: how many the stream holds, how many their session received by the comparison cut, and the time from the storage of each to its receipt.

<!-- envoyload:catalogue:begin -->

| Name | Kind | Parameters | What the driver does | Evidence outside the program | Record |
| --- | --- | --- | --- | --- | --- |
| `register` | event | `sessions` | Registers that many new sessions, each at its assigned replica (`POST /v1/interests/subscribe`). | each registration's answer, with the listener that gave it and its `gap`; made once each new session has an accepted one | `events.register` |
| `clean_stop` | event | `sessions` | Stops that many sessions as a client's stop does: each hands back its roles, deletes its session (`DELETE /v1/sessions/<id>`) and closes its connection. | each delete's answer; made once each says that the registration is gone (`deleted` is `true`) | `events.clean_stop` |
| `new_delivery_epoch` | event | `sessions` | Stops each of that many sessions as `clean_stop` does, then starts it again with a new delivery epoch and client instance. | each delete's answer, as for `clean_stop`; made once a listener has also accepted a registration of each session that names an epoch and an instance no earlier one named | `events.new_delivery_epoch` |
| `reconnect` | event | `sessions` | Each of that many sessions closes its connection. Once all are closed, each registers again with the same listener. | each registration's answer, an accepted one for each session within the settle bound; frames each session reads while assigned to the same listener, with their reply subjects | `events.reconnect` |
| `reconnect_all` | event | none | Every session closes its connection. Once all are closed, at `all_closed_at`, the driver stores one message for each session that reads its messages at once. Then, at `reconnect_at`, all connect again at once, each registering with the replica after its own, and the event ends once each has its message. | each message that waited, as the stream stored it (`messages_waiting`); each registration's answer; frames each session reads while assigned to its new listener, with their reply subjects | `events.reconnect_all` |
| `slow_recipients` | event | `share` | That share of sessions, taken from those that read their messages at once, gives one receipt each 10 seconds from then on. Stores 3 messages for each of them close together, so that the second and the third wait. | `messages_stored` and `slow_receipts`: when each session had each of those messages and gave its receipt; made once each has a receipt, none sooner than 10 seconds after the session's last one, less 1%, and each later message waited for it. `receipt_waits` holds the waits seen, `not_slowed` the sessions that did not wait | `events.slow_recipients` |
| `absent_recipients` | event | `share` | That share of sessions, taken from those that read their messages at once and so from none that is slow, stops reading; a message stored from then on counts as absent for it. Stores one message for each of them and watches for 2 seconds. | `messages_stored` and the transcripts; made where no chosen session has received its message. `received_anyway` counts those that have | `events.absent_recipients` |
| `kill_delivering_replica` | event | `machine_id`, `messages_after_move` | Runs the hooks registered before a kill, takes a process sample, then sends `SIGKILL` to that replica's process, which does not start again in the run. Right after the kill it stores one message for each of the replica's sessions that read their messages at once, up to 32 at a time, and each session registers with a surviving replica as soon as its own message is stored; the others register at once. Beside that the driver stores `messages_after_move` messages, one after another, to the sessions that read their messages at once. | the process's Wait result, which must name the kill as its end; each message that waited, as the stream stored it (`messages_waiting`); registration answers at the survivors; frames each moved session reads while assigned to a survivor, with their reply subjects | `events.kill_delivering_replica` |
| `rolling_restart` | event | `machine_id`, `new_instance_id`, `messages_after_move` | Starts the generation `new_instance_id` with the replica's machine id, its own address and inbox prefix while the old process runs and holds the machine's binding, and waits until it answers on `/v1`. Runs the hooks registered before a `SIGTERM`, sends the old process `SIGTERM`, and from that signal on moves all the replica's sessions to the new address at once, while the driver stores `messages_after_move` messages to those of them that read their messages at once. Waits for each moved session's registration answer within the settle bound, and records the messages' delivery. Once the old process has ended on its `SIGTERM`, stores one more message to a moved session, which only the new process can deliver, and waits for it (`stored_after_old_process_ended`). | both processes' starts and Wait results; the new process's `/v1` answer; registration answers; frames each moved session reads while assigned to the new generation, with their reply subjects | `events.rolling_restart` |
| `kill_nats_server` | event | `server`, `down_for` | Moves the notification stream's leadership to that server (`STREAM.LEADER.STEPDOWN` with `placement.preferred`), waits until it leads and each replica is current, and 10 seconds more. Then it kills the server's `nats-server` through its node supervisor and starts it again after `down_for`. From the kill on it publishes a probe every 50 ms, none waiting for another, until the stream accepts one; that answer ends the probes that still wait for theirs. A stream that accepts none within `down_for` and one minute of the kill fails the event. The event ends once the killed server answers its `/healthz` again, and fails without a kill where the server does not lead the stream just before it. Refused for `observer_server`. | the stream's leader before the move, just before the kill and after the server is back, and whether the killed server led the meta group too; the supervisor's kill and start; the first probe the stream accepted, with when it was sent (`stream_publish_accepted`); the killed server's `/healthz`; the server's id from its `/varz`, which names one process: it answers before the kill, not after it (`nats_down`), and as another process once it is back (`nats_back`) | `events.kill_nats_server` |
| `revoke_credential` | event | `sessions` | Takes that many sessions that read their messages at once, none slow or absent, and revokes one after another. For each it claims a role of the session's own and follows a topic of its own, and from 1 second before the session's own revocation to 5 seconds after it sends it a message every 100 ms on each path: to it, to that role and to that topic, none waiting for another. It revokes the credential only once a message has arrived on each path: the broker stand-in answers its token as revoked, and a reload of the NATS authorization drops its user's grant. The credential does not come back in the run: the session goes on registering, NATS refuses its connection, and each later delivery to it counts as absent. A session that received every message sent it fails the event. | the reload's answer; the stand-in's answers; which servers admit a connection with the session's own credential, at least one before the revocation (`admitted_before`) and none after it (`admitted_after`), so a credential that is revoked already fails the event; each message that the stream stored on each path (`sent_on_paths`), and how many sends the system refused (`refused_on_paths`); each path's last message in the session's transcript, and the first one it missed | `events.revoke_credential` |
| `nojs_requests` | event | `share` | Sends JetStream API requests from `NOJS` as `harness-nojs`, at that share of the calls the step's `api.total` counts. It reads `api.total` each 5 seconds and sends what the share still lacks, until the step's schedule ends, so the step's requests come within 5% of the share. The event's evidence holds the step's calls at its last read (`step_calls`) and the requests as a share of them (`share_sent`). An event after it in the same step waits for that end. Needs `audit.nojs: true`. | the `NOJS` advisories that the audit connections received of them (`advisories`), one for each request | `events.nojs_requests` |
| `run_end_stop` | event | none; never in a run file | The driver's own end of every run ("Finalization"): after the workload cut, `SIGTERM` to every listener still running. | each listener's Wait result and both output EOFs | `events.run_end_stop` |
| `drop_after_storage` | fault | `every` (100) | Requires a dedicated listener build tagged `envoyharnessdrop`, never `envoyharnessfault`. After authorization, frame judgment and successful CI-copy resolution, before `publishFrame`, the listener suppresses each `every`-th distinct delivery to a `load-session-` recipient but those of control messages, keyed by session, stream incarnation and stored sequence. It retains decisions for its process lifetime and suppresses every selected retry, calling the consumer's existing `Ack()` without making a recipient receipt. A failed ack still suppresses publication. Pending gap state remains for the next unselected frame. | structured listener discard attempts from process logs, reconciled against the independent full lost set and actual recipient transcripts over the same measured window; missing logs, unmatched identities, received selections or no successful ack-send attempt for a selected tuple fail the fault | `faults.drop_after_storage` |
| `count_at_send` | fault | `absent_share` (0.1) | Needs every live listener to run a build with `tags: [envoyharnessfault]`, whose `cmd/listener/fault_count_at_send.go` counts a frame `received` where the relay counts it sent; the tag is compiled in, so the fault lasts the listener's whole process. That share of recipients is absent from before the first measured delivery to after the comparison cut. | each listener's raw `/metrics` delivered count read before the clock, at the start of the measured window and just before the comparison cut, each body stored as an object; the last two reads are compared, so nothing of the ramp shows the fault, with the distinct receipts in the transcripts of the frames that listener sent whose answers lie between them: each delivery answered `received` or `done` counts once, as the listener counts it, and a `progress`, a `nak`, a silent frame or an answer that did not go out counts none; the counts and receipts summed over the listeners give `excess` | `faults.count_at_send` |
| `lost_publish_answer` | fault | none | At the measured window's start, a running session that reads its frames publishes one marked message (`POST /v1/messages/publish`) on a topic that another session follows for it, through an answer hop on its own path to its listener (`fault_hop.go`), with its own listener client's bearer and HTTP client. The hop serves on 127.0.0.1, forwards the request whole, waits for the listener's whole answer and records its status, then closes the sender's connection without writing a byte: the listener answered, and the sender gets no answer. It never cancels the forwarded request before its answer. It is no lost NATS publish acknowledgement. | the three sides; `listener_status`, the hop's record of the listener's answer, apart from them; shown where the sender's outcome is `unknown`, the hop had the listener's whole answer before it cut the sender, the sender returned no earlier than that cut, and a committed effect is present | `faults.lost_publish_answer` |
| `paused_former_holder` | fault | none | At the measured window's start, pauses the holder of the step's first role with a communication pause, not an OS process suspension: its connection closes and its registrations and frame reads stop, with no deregistration, its session epoch, client instance, roles and resume point kept. A third session publishes 3 marked role messages; another session claims the role with the listener's hard claim, last claim wins, the fault's recorded act (`claim`); the third publishes 3 more; then the former holder resumes with its retained identity. The act ends once each message that no transcript holds has its forward to the next holder, or after 10 seconds. | the three sides, the transcripts holding every receipt and duplicate after the resume; `former_holder` and `current_holder`, read from the role claim store (`envoy_roles`) before and after the act; `former_holder_paused`, whether the driver held the former holder disconnected when the claim landed, and `pause`; shown where it was paused, the two holders differ and a committed effect is present | `faults.paused_former_holder` |
| `role_transfer_unread_mail` | fault | none | At the measured window's start, the holder of the step's first role stays connected and registered but reads nothing (an absent answer policy) while a third session publishes 3 marked role messages to it. Another session then claims the role with the listener's hard claim, the fault's recorded act (`claim`), and the listener copies the former holder's unread role messages to the role's kept lane (`cmd/listener/role_takeover.go`); then the former holder's answer policy is restored. The act ends as `paused_former_holder`'s does. | the three sides, the committed effects with each kept-lane copy of a marked message; `unread_before`, the marked messages above the acknowledgement floor of the former holder's session consumer, read from that consumer before the claim; `former_holder` and `current_holder` as for `paused_former_holder`; shown where `unread_before` is above 0, the two holders differ and a committed effect is present | `faults.role_transfer_unread_mail` |
| `expired_or_restored_stream` | fault | none | At the measured window's start, takes a running session that reads its frames, stores one message for it where it has read none, so that it holds a resume point, and disconnects it as `paused_former_holder` pauses its holder, and another session sends it 3 marked messages. 20 seconds later (`faultExpiryWait`) it lowers the notification stream's MaxAge to 10 seconds (`faultExpiryAge`) with a stream update of the configuration it read, the duplicate window lowered with it where longer, since the server refuses a window longer than MaxAge, and nothing else changed. The server removes every message older than 10 seconds across the whole stream at once, and keeps removing them until the listener's keeper puts the deployment's settings back, within one keeper period (30 seconds): so the fault removes only what has gone unread for 10 seconds, its own messages and any other delivery that old. It reads the stream again, then reconnects the session. No backup or restore. | the three sides; `removal_observed`, the marked sequences gone and the stream's first sequence moved, read right after the update; `gap_told`, how the session was told of them and how long after the update: by the answer to a registration that named the resume point the session held before the marked messages, or by its first frame after the update; `gap_observed`, whether that came within 150 seconds, since the listener reads the stream's first sequence once a minute and tells a gap at the first heartbeat after that; `gap_notices`, the session's gap notices since the act, from its registration answers and frames at the comparison cut; `max_age_restored`, MaxAge read after the settle until it is back at its value before the act, for up to two keeper periods, and recorded as read; shown where the removal and the gap are both observed | `faults.expired_or_restored_stream` |
| `interest_registration` | drive | `topics`, `total_bytes` | Registers one session of its own, with a client instance of its own, with that many topics of that total size, the first a wildcard that covers the next quarter of them, and claims a role for it; then sends its heartbeat, then removes its interest record, an unsubscribe of all its topics. That is the drive's interest removal, no session end. The listener's filter on the session's consumer and the manifest of its chunked record hold only the topics that no other covers, and each must fit one message of 1 MiB: 302 topics of this size that none covers are refused with 413. The removal deletes the record's chunks; the drive then waits for the reaper's next pass, and, while a chunk is left, for the passes that may collect it: up to 15 minutes, since the reaper runs every 5 minutes and leaves a chunk alone for 10. | reads `answers`, `interest_record`, `interest_keys_after_register`, `interest_keys_after_heartbeat`, `claim_revisions`, `second_listener`, `interest_keys_after_deregister` and `interest_record_after_deregister` (after the interest removal and that pass): each request's answer, which must be 200 with no `Retry-After`; the topics' count and bytes, and the record's bytes and chunks; the drive's keys in the listener's interest store after each step, with no chunk key left at the last and, if the session's own key is left, its record holding no topic; the role claim's revision before and after the heartbeat; and how many of the topics the other listener answers | `drives.interest_registration` |
| `held_first_delivery_mention` | drive | none | Makes an issue routed to one session, registers that session as one that takes `steer`, the delivery a mention asks for, refuses Dispatch's own publish to the session's subject, comments on the issue, and, once Dispatch logs the refusal, comments again with a mention of the session. 75 seconds later it grants the publish again. Dispatch sends a mention through the listener, whose grant stands, so only Dispatch's order keeps that send behind the held event. It acts on the run's own Dispatch and listeners, or, where the run gives the drive builds of its own ("Builds", `drive`), on a Dispatch and a listener that it starts for itself, with a database and NATS users of their own, and stops again. | reads `programs`, `order`, `held_delivery` and `stored_mention`: the Dispatch and the listener it acted on, each with its instance id, its build and whether the drive started it (`own`); the time of each of the event stored, its delivery refused, the mention stored, the mention still pending, the delivery granted again, the event received and the mention received, which must stand in that order; and each copy the session received of the event and of the mention, which must be one of the mention, with its `path`. The path must be `mention_send`, Dispatch's own send of the mention, which the Dispatch the drive acted on names as the comment's delivery: `event_copy` is the outbox's copy of the comment's own event, another message, whose order shows nothing of the send's. A send that Dispatch records as failed is a drive that was not made, and its error is Dispatch's own. Dispatch's log shows the wait: its WARN of a held mention with `held_for` of a minute or more, or, at a build that logs none, its failed publishes of the held event over a minute or more | `drives.held_first_delivery_mention` |
| `role_holder_kill` | drive | none | Starts two sessions of its own, gives a role of its own to the first, which answers nothing, stores role messages for it, kills it, and gives the role to the second. No schedule names either session, so nothing registers the killed one again. Then another session of the run sends one message to a second role, which no session has held, and once the stream holds it, the drive gives that role to the second session too. A session must send it: a listener keeps no such message whose sender it cannot tell of the end, and passes over a kept one that its own sender claims the role for. It covers a message kept because its role is unclaimed, not one kept because its holder lapsed, which takes the 5 minutes that a session stays live. | reads `deliveries_to_next_holder` at the phase's end: the killed holder, the next one, the messages owed, and every copy of them that any session received; the next holder must have received each at least once, and no other session any; and `kept_role_message`: the message to the role that no session had held, each copy of it that the stream held before the claim, with its sequence and its subject, when the claim was answered, and every copy that any session received; the stream must have held it on the role's kept lane alone, and the next holder must have received its forward, stored after that copy, and no other session any; either listener's log holds the line of the take-over's copy, since the next holder's listener makes it | `drives.role_holder_kill` |
| `takeover_stalled_handback` | drive | knob `handback_proxy` | Starts two Dispatch processes of the drive's build ("Builds", `drive`) on a database of their own, each with a NATS user of its own, a GitHub App key made for the drive and a GitHub stand-in that answers 404. The holder of the job intake's durable, `delivery-jobs`, reaches NATS through the proxy; the standby does not. The drive locks the table the holder's handler reads and stores 54 job messages, so all but the first wait in the holder. It stalls the proxy (`internal/stallrelay`, which stops reading the client's socket) and lets the holder acknowledge 37, which fill what the proxy still takes in. Then `SIGTERM` has the holder hand back the 16 that still wait, and the drive names another holder in the hold's row (`duty_holds`), so the holder loses its hold with its naks in its own kernel send queue. The standby creates the durable again, the proxy moves, and the drive ends both processes. A loss that comes more than a second after the stall fails the drive as not made: the holder's NATS client gives up a silent connection by itself two to three seconds after the stall. | reads `client_send_queue`, `handed_back`, `durable_created`, `deliveries`, `naks` and `severed_lines`: the holder's socket in `/proc/net/tcp` before and after the loss; the messages handed back; each incarnation of the durable, with the process whose log says that it took the hold and the server's time of its creation; each delivery, with its incarnation, which numbers its deliveries from 1, its count and its receiver; each `-NAK`, with its time; and the holder's WARN that it severed its connection. It passes where the naks stood in the holder's send queue, none reached the durable once the standby had created it again, the standby's consumer was delivered each message handed back once, and the WARN is there | `drives.takeover_stalled_handback` |
| `role_lane_refused_revoked` | drive | none | Takes the role lane's subscription from the listener's grant while the lane is live, which revokes it, and restores the grant; once the lane is back, takes it again until NATS has refused a new subscription and two probes have failed, and restores the grant. A wait that ends without its line fails the drive, and the grant is restored however the drive ends. | reads `grant_changes`, `lane_revoked`, `lane_refused`, `self_health_probe` and `rebind`: when the drive made each change; the listener's lines of a live subscription that NATS ended, which name its `sid`, and of a new one that NATS refused, which name none; and its lines of each failed probe that names the lane and of each recovery. Each clause reads the lines between its own change and the lane's return | `drives.role_lane_refused_revoked` |
| `two_failed_requests` | drive | none | Starts one listener of the drive's build ("Builds", `drive`) beside the run's own, with a machine id and a NATS user of its own. NATS refuses that user the reads of the session bucket from its stream's leader, and the listener reaches NATS through `internal/unansweredrelay`, a proxy that drops the direct read of one session's key. The drive asks the listener for that session (`GET /v1/registry/<id>`), whose read gets no answer, and 7.5 seconds after the proxy saw that read it deletes another session (`DELETE /v1/sessions/<id>`), whose read NATS refuses. The listener waits 10 seconds for the first read and at most 5 for the second, so the first wait ends inside the second. The drive refuses a build that sets another wait (`storeRequestWaitBuild`, `sendRequestBudgetBuild`), since nothing shows it the end of the first. The two count only where the proxy's own times show that, on one connection of the listener, with no other refused read of that subject beside them. Otherwise the drive makes both again, three times at most, and then ends the run as not made. It shows no consumer create that takes the refusal of a sibling subject: no path of the listener sends such a sibling, so the fix's own tests hold that (`internal/bus/refusal_subject_test.go`). | reads `requests`: each of the two reads with its subject and connection, when the proxy saw it, when the proxy saw NATS refuse it, when the listener's wait for it ended (`ended_at`: its answer's time for the refused read, and 10 seconds after the proxy saw it, worked out, for the unanswered one), and its answer with the subjects that answer names and whether it came once NATS had refused the second read (`answered_after_refusal`). The answer is the route's HTTP answer (`answer_from: http`) or, at a build whose delete answers 200 before it reads the key, the listener's WARN log line `session consumer kept: the session's record could not be read` (`answer_from: log`) | `drives.two_failed_requests` |
| `resend_in_process` | drive | none | Pauses two of the three servers so the stream stores nothing, posts a team publish and a captured publish, posts each again once the server that leads the stream has carried its first publish, and lets the servers go on once the stream has refused each resend as a duplicate still in process. A first publish that does not reach that server, or a resend that the stream does not refuse, fails the drive. | reads `answers` and `in_process`: the two first answers and the two resends', each with when it was sent and answered, the message it names, and whether the stream holds that message once; and, for each publish, what a connection of the harness to that server read there, the first publish's message id and time (`message_id`, `seen_at`) and the stream's refusal of a later publish under that id (`refused_at`, `refusal`). A resend passes with 200 and the first's stored copy, or with 503 `maybe_stored` and `Retry-After: 1` | `drives.resend_in_process` |
| `webhook_replay_in_process` | drive | none | Pauses two of the three servers so the stream stores nothing, posts a `push` webhook delivery, posts it again while the first is in process, and lets the servers go on. Before that it pauses the listener's durable, stores a message whose delivery mode no read can tell, and registers a session of its own on that message's topic, whose consumer starts past it; so the listener's delivery exception for it is made while the stream stores nothing. | reads `answers` and `in_process_lines`: the answers, and whether the stream holds the exception; the listener's `<source> publish in process` line of the replay, and its WARN `listener exception publish in process` where a build logs one. A line that says either publish failed is refused | `drives.webhook_replay_in_process` |
| `undecodable_role_envelope` | drive | none | Publishes directly to a session subject a role frame whose role a read can tell but whose envelope the listener's decode refuses (an event id written as a number). | reads `stored_frames`, `session_copies` and `kept_lane_copy`, all at the phase's end: the stream sequence of the frame (`original`), of each copy of it on the role's kept lane (`kept`), which must be one, and of each copy the listener forwarded to a session (`forwarded`); every copy a session that does not hold the role received, which must be none; and every copy the role's holder received, which must be one, the kept-lane copy or one forwarded from it, each with the `path` it came by; either listener's log holds the line of the kept-lane copy | `drives.undecodable_role_envelope` |
| `unreadable_role_frame_kept` | drive | none | Publishes to the role's kept lane `notifications.envoy.kept.role.<role>` a frame whose role no read can tell, and waits for the sweep that walks the kept lanes, which each listener runs every 5 minutes. | reads `kept_lane_error_line`: the kept-lane walk's ERROR line `listener kept role message cannot be decoded`, in either listener's log, with the error it names | `drives.unreadable_role_frame_kept` |

<!-- envoyload:catalogue:end -->

For `interest_registration`, the `after_deregister` suffix in the recorded field names means after removal of the session's interest, not after the end of its session.

A drive event runs at whatever build its run names, so the work that runs the drives can run each at its fix's build and at that build's first parent.
A run may declare the catalogue drives it covers with `drive_coverage`.
`runs/h-v-drive-22a9041a.yaml` covers `interest_registration` alone; `runs/h-v-drive-events.yaml` omits that field and requires all ten.
The first runs its listener at `22a9041a` beside a Dispatch built from the head, because the causal profile needs Dispatch's intake; the drive reads the listener alone.

`takeover_stalled_handback` tells a build that loses its hold safely from one that does not, and two runs of the drive alone show that it does.
Each runs the head's programs under the profile and gives the drive a Dispatch of its own.
`runs/h-v-drive-3ee43257.yaml` builds it at `3ee4325799214f7590082f5772083c07ec901565`, which severs a connection that may still carry a hand-back once its hold is lost, and passes.
`runs/h-v-drive-5cecedcd.yaml` builds it at that commit's first parent, whose naks reach the standby's consumer after the take-over, and declares `drives.handback` as its expected failure.
If the second run's `drives.handback` passes, the drive tells the two builds apart no longer, and a pass of the first proves nothing.

`two_failed_requests` tells a listener whose failed requests each blame their own subject from one whose do not, and two runs of the drive alone show that it does.
Each runs the head's programs under the profile and gives the drive a listener of its own.
`runs/h-v-drive-98b60ceb.yaml` builds it at `98b60ceb546e943d6d670a76f790986b710440be`, where a read takes only the refusal of the subject it sent, and passes.
`runs/h-v-drive-1fe4920b.yaml` builds it at that commit's first parent, whose unanswered read takes the other read's refusal as its wait ends.
The refused read then ends as a timeout that names no subject, and the run declares `drives.failed-requests` as its expected failure.
Only the refused read's answer tells the two builds apart.
The unanswered read's route answers 2 seconds after it is asked, before NATS refuses the other read, so at either build that answer names no refusal (`answered_after_refusal: false`), and the clause asks of it only that it is an error.
If the second run's `drives.failed-requests` passes, the drive tells the two builds apart no longer, and a pass of the first proves nothing.
At the head the drive shows that each request blames its own subject, and not more: there a refused read ends as soon as its refusal arrives, before the unanswered read could take it.

The drive's listener takes no session, is none of the run's replicas and is in no evaluated metric, no process summary and no count of the record.
While it runs, about 15 seconds and some 12 more each time it makes the two again, it is still one more listener on the run's NATS: it joins the role lane's queue group, so it resolves and forwards a share of the load's role messages, and its durable adds one consumer to the stream, which at the two builds above starts at the stream's first message and at the head at the next one.
The authorization is reloaded as its user is added and again as it is removed.
So no other event runs beside it.
Neither of the two builds serves `/readyz`: the driver takes a listener that answers it 404 as ready once its `/healthz` answers `"status": "healthy"`.

`held_first_delivery_mention` needs Dispatch's own send of the mention, and a listener takes the source `dispatch` from Dispatch's own identity alone.
So a run that names this drive, and no other run, starts a token issuer in the driver (`startDispatchIdentity` in `drive_mention.go`).
It gives each Dispatch a token file (`ENVOY_ACCOUNT_TOKEN_FILE`) and each listener but an edge the issuer, its audience, the one account that it admits and that account as Dispatch's principal (`ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`, `ENVOY_OIDC_ACCOUNTS`, `ENVOY_DISPATCH_PRINCIPAL`).
A build from before those settings ignores them, and its listener takes the source from each caller that it admits, so such a Dispatch sends its mention only through a listener that is as old.
With a newer listener its send is refused, and the drive is recorded as not made, with that refusal.

Two runs of this drive alone show that it tells a Dispatch that keeps the order from one that does not.
Each runs the head's programs under the profile, which needs routes and an intake that neither older Dispatch has, and gives the drive a Dispatch and a listener of its own at one commit.
`runs/h-v-drive-5f3d552e.yaml` builds them at `5f3d552e3706edee7885b891890dc17c03e8090e`, whose Dispatch sends the mention after the held event, and passes.
`runs/h-v-drive-a5fdab4c.yaml` builds them at that commit's first parent, whose Dispatch sends the mention at once while the event waits, and declares `drives.first-delivery` as its expected failure.
If the second run's `drives.first-delivery` passes, the drive tells the two builds apart no longer, and a pass of the first proves nothing.
The drive's own Dispatch reads the run's stream, so give the drive no build that binds the durable `legion-state-events`: it would take that durable from the run's Dispatch, which the profile needs.
A listener of either commit asks a session for its answers on a plain inbox, which the head's session grant refuses, so while the pair runs the driven session's NATS user may publish on every inbox, as it could at those commits.
While the pair runs, about three minutes, its listener is one more on the run's NATS and takes a share of the load's role messages, so neither run names another event.

Each selected drive still needs its complete made record and every required evidence read.
The declaration does not excuse an unknown scheduled event, a missing scheduled drive record or incomplete evidence of another recorded drive; those fail `drives.event-exists`.
`drives.no-loss` holds a drive run to the rule of `events.no-loss`.
A run whose load an older build serves (`before_counters`, with no `drive`) records its lost deliveries, and the clause does not judge them.
A build that a drive alone starts serves none of the load, so beside it a lost delivery fails.
The clause takes the schedule from the committed run file, not from the record's copy (`run.effective`): each event that a phase schedules must be in the recorded phase's list and have a record of that phase, as many times as it is scheduled.

`TestEachDriveParsesItsCapturedLogLines` checks each drive's parse against lines written in each program's own format and against a real program's lines, `testdata/captured/drive-logs/<drive>.txt`: the lines that the drive's record named in a passing run of `runs/h-v-drive-events.yaml`, or, for `role_lane_refused_revoked`, in a passing test on a real listener (`testdata/captured/README.md`, "The drives' log lines").
A store fault's record compares three observations of it, each with its own source and its own read time: `sender_status`, the sender's own call outcomes (`accepted` for a 2xx answer, `refused` for another answer, `unknown` for none, and `mixed` where its sends differ), at its last send's return; `recipient_transcript`, one effect, the event id that the frame itself carried, for each distinct receipt of the fault's messages in the transcripts at the comparison cut, by session, stream sequence and event id, so a second session's copy is a second effect; and `committed_effect`, each of the fault's messages read again from the stream by its sequence after the settle.
`sends` sets each send beside its own message, by the number that its text carries: an accepted send has its message once, a refused one has none, and one with no answer at most one.
`misreceived` names each receipt whose frame carried another event than the stream holds at its sequence, or that reached another session than the one the message was owed to.
`agree` needs all of it: the two lists of effects equal, each send in agreement with its own message, and nothing misreceived.
A role fault's message counts there once, whatever copies of it the stream holds, and `handovers` names them: its first store, its copy on the kept lane, that copy's forward to the next holder, and who received it first.
A message with a forward and no receipt, or with neither, reached nobody.
Each fault marks its messages with a text of its own, and its act takes them by that text among those stored after the stream's last sequence before its first send.
A message gone from the stream is an empty observation; an observation that is absent, failed or unreadable is no evidence and fails the fault.
`agree` is an observation, false or duplicate effects included, and fails nothing; a fault run whose record does not show its fault, or whose observations are missing, fails its check.
A store fault's acts run in the events' lane beside the load and never wait: a wait is an act at a later offset, so a phase whose schedule ends before its fault's last act is refused.
A phase that schedules an event in the 20 seconds after its ramp, while `expired_or_restored_stream` keeps its session's turn between two acts, is refused too: the event could wait for that turn, and the act that gives it back waits for the event.

A `drop_after_storage` run keeps its listener processes running through a one-minute ramp, ten-minute steady window and two-minute settle.
It permits one phase, no stepped schedule, one process generation per listener and no events that move sessions or restart processes.
Before the schedule starts, the driver verifies every live listener's recorded binary and tag, then checks the same process identities and builds at the comparison cut.
The phase's `every` must match the tagged-only linker string `main.harnessDropEveryBuild`, default `"100"`; set `builds[].flags.harnessDropEveryBuild` to change it, not raw linker flags.

The listener counts every stored delivery to a `load-session-` recipient, whatever the message's source, summary or form: a frame that is no JSON, or no envelope, counts too.
It leaves out the harness's own control messages, those of its recovery probes, events, other planted faults and drives: each holds the text `envoyload-control` in its bytes (`harnessdrop.ControlMarker`).
The listener and the driver take this one rule from `internal/harnessdrop`, and each entry of the `stored_messages` evidence says in `Control` whether the driver read the marker.
Each listener process drops each `every`-th delivery of its own count, which runs from the process's start and so through the ramp.
Setup, readiness, probes, authorization, withholding and role takeover keep their normal behavior.
Normal listener builds compile the hook to a no-op.
Neither a consumer ack nor a discard line counts a delivery sent, received or done, or makes a client reply or a recipient transcript.

`discard_records` preserves each JSON-readable Info line whose message is exactly `envoy harness discarded stored delivery`.
Each attempt retains `machine_id`, `process_id`, `session_id`, `stream_id`, `stream_seq`, `subject`, `stored_at`, `delivered`, `ack_sent` and `error`, plus the log time and the process spool's `instance_id`.
The reader refuses malformed or truncated selected records, missing or mistyped fields, and inconsistent ack outcomes.
An ack error is retained; a later successful retry of the same selected identity can supply its successful ack send, but neither line is an independent consumer-floor read.

The harness's ordered consumer still records every physical store, and the independent recipient ledger and actual transcripts still decide every eligible, delivered, absent and lost count.
`lost_deliveries` preserves that count's complete lost set; `stored_messages`, `eligible_deliveries` and `stream_id` preserve its independent reconciliation inputs.
Removing injector logs changes none of that accounting.
`dropped` counts distinct selected session/stream/sequence identities in the measured window, while `discarded_attempts` counts their attempts including retries.
`matched_lost` counts the independently lost identities explained by successful selected ack sends with no recipient transcript.
`reconciliation` retains `unexplained_lost`, `unmatched_discards`, `received_discards`, `ack_failures`, `outside_window` and `after_cut`.
A drop of a control message, or of a delivery to a session outside the schedule, is an unmatched discard.
`reconciliation.eligible` is the window's deliveries that the fault counts.
`reconciliation.processes` holds each listener process that dropped or delivered one of them, or dropped one stored outside the window: `instance_id`, `process_id`, its `eligible` deliveries of the window, how many of those it `dropped`, and `outside_window`, how many it dropped that were stored outside the window.
`process_id` is empty for a process that dropped none.
`reconciliation.processes_dropped` counts the processes with at least one drop inside the window.
Of any deliveries that follow one another in a process's count, the process drops 1 in `every`, within one; the window's deliveries follow one another unless one stored outside the window reached the process between them.
The measured storage window is `[measured_from, workload_stopped_at)`, including its first instant and excluding its end.
Ramp stores and post-window stores remain outside it even when their discard attempts arrive later; a measured delivery's late recipient arrival before the comparison cut still disproves its loss.
Collateral loss remains in the full `lost` and `lost_share`: the judge holds that full loss, not only the explained drops, to two bounds.
It lies within 50% of `1/every` (0.5% to 1.5% at every 100).
It is `1/every` of the window's `reconciliation.eligible` deliveries too, within one for each process that `reconciliation.processes` lists, since each listener process counts to `every` alone.
A log-only discard, unmatched identity, selected tuple without a successful ack send, receipt of a selected delivery, missing evidence or out-of-band full loss is incomplete evidence, never a successful expected `events.drop` failure.

An event's `evidence` entries hold JSON in `detail` for these four `kind` values:

| Kind | Records in `detail` |
| --- | --- |
| `registration_transcripts` | Registration answers of the sessions the event acts on; for a replica move, only the moved sessions. |
| `recipient_transcripts` | Frames of those same sessions. |
| `moved_registration_transcripts` | Registration answers of the moved sessions, captured after the move's registration wait. |
| `post_move_recipient_transcripts` | Frames of the moved sessions, captured once each of the event's messages was delivered. |

Each field is scoped by session, from the step's record-period start through that evidence entry's capture time, not from the event's start.
The move fields include the moved sessions' pre-move records as well as their records at the new listener; `post_move` describes when evidence is captured, not a time filter.
`reconnect_all` acts on every session, so its transcript evidence includes every session.
The phase's whole transcripts remain the source for whole-population comparisons.

Each frame record keeps two observations apart: `ListenerInstance`, the listener the harness assigned the session to when the frame came, and `ReplySubject`, the reply subject the frame carried, with `ReplyInbox`, that subject without its last token.
The harness reads no listener or process from the reply subject, and the assignment does not show which process sent the frame.
A non-edge listener puts the reply subjects of its relay frames and connection probes under a fresh `_INBOX.` inbox of its connection (`startSessionRelays` in `cmd/listener/session_relay.go`).
An edge listener puts them under its machine's receipt family.
An edge generation's API requests carry its `inbox_prefix`; at the head, neither a non-edge generation's API requests nor any relay frame or connection probe names its generation by prefix.

The kill and the rolling restart run the hooks registered before a kill and before a `SIGTERM`.
Side A registers none.

Each event's maker that `RunEvent` calls runs inside the event bracket hooks (`RegisterEventBracketHook` in `events.go`): each event and drive event of a step, and the driver's `run_end_stop`.
A planted fault that makes sessions absent (`count_at_send`, when it arms) runs no bracket hook.
The registered hooks run in registration order, the first outermost, around the hooks of the event's context (`EventContext.BracketHooks`).
In a load run each step's context takes the hooks of the run's runtime options (`WorkloadRuntimeOptions.EventBracketHooks`, which a test sets, and which no other run sees); a hook there with no function is refused before the run starts.
A hook, and an event's maker, controls the run's probe through `EventContext.Probe`, nil where the run names no probe ("The probe").
A hook takes a reading, calls `run`, which runs the maker, takes another reading once `run` returns, and adds both to the record `run` answered (`EventContext.AddEvidence`).
A reading taken before `run` keeps its own time when the hook adds it to a record of its own and appends that record's evidence to the one `run` answered.
The maker's error and its partial evidence stay in the record, and an error of the hook's own is joined to the maker's and fails the event.
`run` runs the maker once: a second call runs nothing and answers an error.
A hook that returns without calling `run` fails the event, whose error says the maker never ran, and so does one that returns a record other than the one `run` answered.
A run with no bracket hook calls each maker alone.
Side A registers none.

## Setup hooks

A setup hook is a step another side adds to a load run's setup (`RegisterSetupHook` in `workload.go`).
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

A session identity source is what another side adds to reserve the sessions its makers start during a load run (`RegisterSessionIdentitySource` in `workload.go`), beyond the schedule's (`load-session-<n>`), the `register` events' (`load-event-<n>`), the `role_holder_kill` drives' (`load-drive-killed-holder-<n>` and `load-drive-next-holder-<n>`) and the probe's (`probe-<instance_id>`).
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
Apart from the settle, registration pause, listener NATS interposition and reader-case parts described here, nothing the view gives changes the run's offered load, events or faults.

The view (`DriverView`) gives:

- **The cluster as the observer sees it**: `ObserverConn`, the observer connection, as `harness-observer` to the run's servers with inbox prefix `_OBSERVER`, opened at the first call and closed after `programs_stopped`, before the audit's drain; `ObserverIdentity`, its user, account, inbox prefix and connection name; `Servers`; every page of a server's `/connz?subs=1&auth=true` through `Connz`; and `Varz`.
  `HarnessIdentities` also lists the admin requester (`harness-admin`, `_INBOX.harness-admin`), without credentials, before any measured generation starts.
  Its explicit prefix identifies its requests even after its connection closes.
  The observer user subscribes `$JS.API.>`, `$JS.ACK.>`, `$JS.EVENT.ADVISORY.CONSUMER.>`, each generation's `<inbox_prefix>.>` and `_OBSERVER.>`, and publishes nothing but JetStream API reads (account, stream and consumer info, names and lists, and stored-message gets): the servers refuse it any other publish or subscription.
  The audit's known clients file its connection as the observer's, and each step's tally names its advisories apart ("The API audit record").
- **Each NATS server's log** (`ServerLogs`): each server's name, its log file (envoy-node's `-log`, `<work dir>/out/<name>.log` in the Job) and the log as the server wrote it up to the read, in whole lines, a line still being written left out; the run stops no server, so a read works through the finalization.
- **The generations** (`Generations`): each program generation whose process runs, with its address, inbox prefix, NATS user and start, and its process's output spool (`Spool`), as the probe's generations give theirs, whose stdout and stderr `ProcessSpool.Snapshot` reads while the process runs; and `Metrics`, the raw body of a running generation's `/metrics`, read now and whole: an answer other than 200, an empty body or a body cut short is an error.
  Each generation of the listener's observation build (`tags: [envoy_observation_test]`) gets `ENVOY_OBSERVATION_ADDR=127.0.0.1:0`, so it binds its control on a free loopback port and names it in its log line `observation control listening`, field `addr` (`cmd/listener/observation_hooks_control.go`), which its spool reads; no other listener gets that setting, and a run of `core` alone sets it on none.
- **The settle** (`Settle`): the last step's settle, once its producers stopped: the phase and step, when the producers stopped, the fence the settle read the stream to, when the deliveries settled, the live work then (the step's deliveries from storage to receipt, each outstanding one and the intentionally absent sessions, kept apart), and its consumer read.
  Called earlier from an observer's goroutine, it waits for the settle; reading it stops nothing.
- **The registration pause** (`PauseRegistrations`): stops new registration requests and returns after every in-flight request is recorded, with an idempotent resume function.
  It fails when the run has no session driver.
  Use it only for a finite scrape after the producers stop, and resume before stopping, moving, closing, disconnecting or waiting on registration-producing work: a registration waiting for the pause cannot be cancelled.
- **The stored stream** (`StoredThrough`): every message the run's own ordered consumer of the notification stream recorded (`OfferedTracker`), in stream order, once it has recorded the stream through the sequence asked for, a copy; it fails where its context ends first, and a call after the run ended, when the consumer records nothing more, waits for a sequence past the last it recorded until then.
- **The record so far** (`Record`): the frames and registrations of the current step, the running sessions, the program map with each start and end, the process samples, the events, faults and drives of the steps that ended, the consumer reads and the last one, the phases, the rule evaluator's section with its intervals, and the series each generation of a baseline build served at the evaluator's start.
  It also holds each relay frame a simulated session's own subscription on its relay subject received since the first step began (`Arrivals`), kept on arrival before the session's answer policy or an absent session's drop applies: the session, when the frame arrived, and its subject, stream id, stream sequence, delivered count, stored time and gap.
  Connection probes are not frames, and a session whose connection the driver closed holds no subscription, so a frame sent to it is in none.
  Only a run that selects an observer other than `core` keeps them; the observer user holds no subscription on the relay subjects, since the send route reads a relay subject no subscription holds as a stopped session.
  The record also holds the session driver's whole-run `Ledger` (`DriverLedger`): each session, its plugin and plugin version, each listener span from an accepted registration until its next accepted registration at another listener or a confirmed `deleted:true`, and each role span until its accepted hand-back, confirmed delete or another session's accepted claim.
  Its `Registrations` and `Stops` retain every request across phase-record resets.
  Each registration records `RequestRecorded`, `SentAt`, `Plugin`, `PluginVersion`, `ClientInstanceID` and `ResumePresent` from the actual request, with its answer time and status, and a keep-alive also `KeepAlive` and `KeepAliveLagMS` ("The session driver").
  A cancelled request whose admission is unknown stays recorded with status 0.
  And it holds each send to a role the run made, in the order sent (`RoleSends`, each a `DriverRoleSend`): the role, the path `publish` (a publish to `notifications.role.<role>`, the one route by which the run sends to a role), the caller class and caller as `roleSendCaller` (`cmd/listener/request_record.go`) classes the credential (`shared_token` for the run's bearer, with the source session the request names), the listener generation that answered, when, and the answer's status.
  And it holds each gap of the sessions' own NATS connections since the first step began (`ConnectionGaps`, JSON `connection_gaps`, each a `ConnectionGap` as `$defs.connection_gap` of `testdata/results-v1.schema.json` names it), as each connection's own nats.go handlers report it, through wrappers that still call every handler the workload's connect set: each slow consumer with its session, its subscription's subject and its time, and each disconnect, with its error (none for a close, the driver's own among them), and reconnect, with its session and time; nats.go reports a subscription's slow consumer once until it catches up, so the record also gives each open relay subscription's dropped messages, read when the record is read (`SubscriptionDrops`, JSON `subscription_drops`, each a `SubscriptionDrop`, `$defs.subscription_drop`).
  A run with none gives empty lists; a closed subscription, whose count its client no longer reads, is left out of the drops.
  After the workload cut, until the last finalizer returns, its frames, registrations, sessions and arrivals are those the run's sessions held when the run abandoned them.
- **The probe** (`Probe`, the run's `ProbeControl` with each generation's start, nil where the run names none) and `LastScrapes`, the rule evaluator's `lastScrape` of each generation, read now from Prometheus's `/api/v1/targets`.
- **The run's own results folder** (`ResultsFolder`): a reader of `results/<results_folder>/envoy-harness/` of the bucket the attempt writes to, which lists the folder's runs and reads a run's newest attempt, the one `ReadAttemptState` finds, with its `results.json` and `artifacts/api-proof.tgz`, each with the generation the bucket lists, its size and its SHA-256.
  It has no write and no delete, and it refuses any name outside that folder.
  A run with no attempt, and a newest attempt with no `results.json` (running, failed or killed), are an error that wraps `ErrNoResults`, which `errors.Is` tells from a read that failed.
- **The reader cases' driver-held parts** (`ReaderCases`), only in a run whose check's manifest names a reader case (the clauses `traffic.binding-gauges` and `traffic.binding-freshness`), and nil in every other run.
  They act on the run, from a hook at `producers_stopped` or `before_end_stop`, or after `Profile` returns: the replica controller; the run file's next generation of a listener; a normal registration and a role claim through a listener generation's `/v1`; `Profile`, which waits until every phase's producers stopped and the last step settled; `DeliverRole`, which publishes a marked message to a role through a listener generation and waits until the role's holder among the run's sessions reads a frame of it while it is that generation's session; and `RecreateDurable`, which deletes a machine's binding durable as `harness-admin` and makes it again with its configuration.
- **The records only an observed run writes**: each phase record's `offered_labels`, the values the step offered of each label of the listener's that a series keeps whole, from the step's start until its record, as the listener labels them: `source` and `topic_prefix` (`metrics.TopicPrefix`) of `envoy_messages_received_total`, of each message the stream stored that a listener decodes and counts, a forward copy left out; `path` of `envoy_listener_requests_total`, the listener's route pattern of each `/v1` request the run sent a listener; `path` of `envoy_webhook_body_refused_total`, of each webhook delivery, a profile's or the corpus replay's, any of which the body budget can refuse; and `machine` of `envoy_listener_start_time_seconds`, of each listener generation that ran in the step.
  And `served_series` of each listener build from a commit: each line of `packages/envoy/cmd/listener/testdata/served-series.txt` as the build's worktree held it, read before the builder removed the worktree; a build record has no `served_series` for another program, a build by digest or a commit with no such file.
  A run of `core` alone writes neither, so its phase and build records keep their shape.

An observer's finalizer gets the recorded workload cut and a copy of the load sections (`FinalizationInput.WorkloadCutAt` and `Load`), and may set the record's `comparison` (`FinalizerResult.Comparison`, "Other parts of the record").

The focused control check starts actual listener binaries through this driver, not a shell listener:

```sh
go test -count=1 -parallel=1 -timeout=5m \
  -run '^TestOnlyAnObservedRunGivesTheListenersObservationBuildItsControlAddress$' \
  ./loadtest/envoyload
```

Run it from `packages/envoy`; the fixture builds the child with its observation tag, while the outer test needs none.
It reads the child's logged loopback control address, and keeps normal-build and core-only cases.

## The checks of side A

Each check's runs are committed run files, so a tester runs the same files.
The clause ids are those of `clauses.go`, which lists every clause of every check before any handler registers; a record without a verdict for a required clause is incomplete and never passes.
`TestEveryCheckHasItsRunFilesAndControls` reads the three tables between these markers and holds them to the manifest of `clauses.go`.

<!-- envoyload:checks:begin -->

| Check | Run files | Controls | In the pod |
| --- | --- | --- | --- |
| `h-v-job` | `runs/h-v-job-9c715778.yaml` (10 minutes, the listener by digest at `9c715778`, `before_counters: true`); `runs/h-v-job-head.yaml` (10 minutes, built from the head's commit) | `runs/controls/h-v-job-no-such-digest.yaml` (`variant: invalid_build`, a digest that does not exist: the judge reads `failed.json` and no offered load); `runs/controls/h-v-job-drop-listener-series.yaml` (1x, one-minute ramp, five-minute steady load) with `controls/h-v-job-drop-listener-series.patch` on the head's listener build, which then serves no `envoy_sessions_without_consumer`; `controls/h-v-job-not-run-from-scrape.patch` in a copy of the harness's checkout, where the evaluator's test of a dropped listener series fails (below) | `git ls-files 'packages/envoy/**/nats-*.tgz'` prints one path; in a copy of the harness's checkout with `controls/h-v-job-not-run-from-scrape.patch` applied, `go test -count=1 -run '^TestTheEvaluatorReportsARuleOfAnOlderBuildAsNotServed$/^a_listener_series_the_head_lacks_makes_its_rule_not_served$' ./loadtest/envoyload/` fails |
| `h-v-profiles` | `runs/h-v-profiles-axes.yaml` (one phase per axis, each 20 minutes after its ramp, with that axis doubled) | `runs/controls/h-v-profiles-coupled.yaml` (the doubled `live_sessions` phase alone, one-minute ramp and five-minute steady load) with `controls/h-v-profiles-coupled-axes.patch` on the harness; `testdata/profiles-missing-axis.yaml` | `go test -run '^TestEveryCommittedProfileVersionHoldsEveryAxis$' ./loadtest/envoyload/`; `go run ./loadtest envoy-profiles compare -version provisional-measure-2026-12-01 -traffic loadtest/envoyload/testdata/traffic-one-axis-25.json`; `go run ./loadtest envoy-profiles show -version provisional-measure-2026-12-01 -scale 10`, then `-scale fanout` and `-scale topics` |
| `h-v-event-faults` | `runs/h-v-events.yaml` (30 minutes, each event of R3 once, the `core` observer alone: `reconnect_all`, `slow_recipients`, `absent_recipients`, `kill_delivering_replica` and `rolling_restart` each with its `messages_after_move`, `kill_nats_server` and `revoke_credential`); `runs/h-v-events-drop.yaml` (one-minute ramp, ten-minute steady load, two-minute settle, dedicated tagged listener processes, `drop_after_storage`); `runs/h-v-events-faults.yaml` (normal listener builds, 10 minutes each for `lost_publish_answer`, `paused_former_holder`, `role_transfer_unread_mail` and `expired_or_restored_stream`); `runs/h-v-events-count-at-send.yaml` (10 minutes, `count_at_send` with `absent_share: 0.1`) | the planted faults: each fault's run names in `expect_fail` the clauses its fault breaks, and the `count_at_send` run must pass with its positive excess | none |
| `h-v-memory` | `runs/h-v-memory.yaml` (the stepped schedule `[1, 2, 4, 6, 8, 10]` on store volumes of 1,000 GiB, no `audit`) | `runs/controls/h-v-memory-skew.yaml` (`reads_skew: 6s`, steps `[1]`); `runs/controls/memory-late-response.yaml` (`reads_response_delay: 6s`, steps `[1]`); `runs/controls/memory-cut-memstats.yaml` (steps `[1]`) with `controls/h-v-memory-cut-memstats.patch` on the harness; `runs/controls/memory-gcsys.yaml` (steps `[1]`) with `controls/h-v-memory-gcsys.patch` on the harness | none |
| `h-v-api-audit` | `runs/h-v-api-audit.yaml` (run after `runs/h-v-memory.yaml`, with the same profile version, seed, builds, programs, reads and step durations, and `audit`) | `runs/controls/audit-tenth-left-out.yaml` (steps `[1]`) with `controls/h-v-api-audit-tenth-left-out.patch`; `runs/controls/audit-busiest-twice.yaml` (steps `[1]`) with `controls/h-v-api-audit-busiest-twice.patch`; `runs/controls/audit-pending-limit.yaml` (`audit_pending_limit`, steps `[1]`, 256 pending bytes); `runs/controls/audit-skip-readiness.yaml` (`audit_skip_readiness`, steps `[1]`); `runs/controls/audit-nojs-counted.yaml` (`nojs_requests`, steps `[1]`, with `controls/h-v-api-audit-nojs-counted.patch`); `runs/controls/audit-nojs-apart.yaml` (`nojs_requests`, steps `[1]`); `runs/controls/audit-hold-30s.yaml` (`variant: hold_last_advisories`, steps `[1]`) with `controls/h-v-api-audit-hold-30s.patch`; `runs/controls/audit-close-after-10s.yaml` (steps `[1]`) with `controls/h-v-api-audit-hold-30s.patch` and `controls/h-v-api-audit-close-after-10s.patch`; `runs/controls/audit-hold-3s.yaml` (`variant: hold_each_advisory`, steps `[1, 2]`) with `controls/h-v-api-audit-hold-3s.patch`; `runs/controls/audit-made-record.yaml` (steps `[1, 2, 4, 6, 10]`, no Job); the record `testdata/api-audit-control-record.json` of that schedule with its copies `testdata/api-audit-control-record-last-20-out.json` and `testdata/api-audit-control-record-timestamps-moved.json` | `go test -run '^TestTheAuditTallyParsesEachCapturedAdvisory$' ./loadtest/envoyload/`; `go test -run '^TestTheAuditRunReadsAtTheQuietPointAndClosesAtTheMarker$' ./loadtest/envoyload/`; `go test -run '^TestAProgramsCallsAreTalliedUnderTheNamesTheServersSaw$' ./loadtest/envoyload/`; `go run ./loadtest envoy-judge -check h-v-api-audit -record loadtest/envoyload/testdata/api-audit-control-record.json`, and the same for each copy |
| `h-v-replay` | `runs/h-v-replay.yaml` (10 minutes, the fixture corpus at a stated rate, with `foreign_secret: 1`) | the `foreign_secret` delivery of the same run | `go run ./loadtest envoy-corpus -out "$TMPDIR/corpus"`, then `envoy-stage corpus` |
| `h-v-drive-events` | `runs/h-v-drive-events.yaml` (each drive event once, at the head); `runs/h-v-drive-22a9041a.yaml` (`interest_registration` at `22a9041abac63b2a8da34a9421dc0d9348a1e92b`, built from its commit); `runs/h-v-drive-5f3d552e.yaml` (`held_first_delivery_mention` alone, with its own Dispatch and listener at `5f3d552e3706edee7885b891890dc17c03e8090e`); `runs/h-v-drive-98b60ceb.yaml` (`two_failed_requests` alone, with its own listener at `98b60ceb546e943d6d670a76f790986b710440be`); `runs/h-v-drive-3ee43257.yaml` (`takeover_stalled_handback` alone, with its own Dispatch at `3ee4325799214f7590082f5772083c07ec901565`) | `runs/controls/h-v-drive-events-unknown.yaml` (an event the catalogue lacks, refused at render and judged on a copy naming it); `runs/controls/h-v-drive-events-reading-proxy.yaml` (`handback_proxy: reading`, `takeover_stalled_handback` alone with `drive_coverage`); `runs/h-v-drive-a5fdab4c.yaml` (`held_first_delivery_mention` alone, with its own Dispatch and listener at `a5fdab4c2282fe94a35a5b09304b8336464ac9b6`, the first parent of `5f3d552e`); `runs/h-v-drive-1fe4920b.yaml` (`two_failed_requests` alone, with its own listener at `1fe4920b15825cc0bc6bdb672699731289ef689c`, the first parent of the other's); `runs/h-v-drive-5cecedcd.yaml` (`takeover_stalled_handback` alone, with its own Dispatch at `5cecedcd4336273c28541409396b0fd147b73450`, the first parent of the other's) | none |
| `h-v-architecture` (no judge: recorded with `dispatch result` from these commands' output) | none | a copy with a file under no note's path | `git diff --name-status <base>...HEAD`, the base being the branch this one stacks on, then `main` once it holds that branch; `yq --front-matter=extract '.paths, .depends_on' .dispatch/architecture/*.md`; `cd packages/envoy && go list -json <each Go package the change adds or changes>`, each import of another component's package compared with `depends_on`; `cd packages/envoy && go run ./cmd/architecture-check ../../.dispatch/architecture` |
| `h-v-production` (the tester's, after both repairs have merged) | `runs/h-v-production.yaml`, from the harness's commit, with `-merge-commit` set to the later merge commit on `main` | the same run with `-merge-commit` set to the harness's own commit, judged against the merge commit; a production record with a build identity left out | `gh pr view <number> --repo <owner>/<repository> --json mergeCommit --jq .mergeCommit.oid`, the judge's `-merge-commit` |

| Check | Side A's required clause ids |
| --- | --- |
| `h-v-job` | `job.cluster`, `job.replicas`, `job.harness-identity`, `job.target-identity`, `job.durable-results`, `job.profile`, `job.chart-once`, `job.not-served`, `job.refusals`, `job.invalid-build` |
| `h-v-profiles` | `profiles.axes`, `profiles.burst`, `profiles.question-map`, `profiles.compare`, `profiles.ten-times`, `profiles.recipient-distribution`, `profiles.topic-distribution`, `profiles.stress-fanout`, `profiles.stress-topics`, `profiles.independent-offer`, `profiles.not-served`, `profiles.refusals` |
| `h-v-event-faults` | `events.counts`, `events.timings`, `events.consumer-reads`, `events.stream-bytes`, `events.kv-rate`, `events.resources`, `events.no-loss`, `events.drop`, `events.count-at-send`, `events.drive-faults`, `events.not-served`, `events.refusals` |
| `h-v-events` | `events.counts`, `events.timings`, `events.consumer-reads`, `events.stream-bytes`, `events.kv-rate`, `events.resources`, `events.no-loss`, `events.drop`, `events.count-at-send`, `events.drive-faults`, `events.not-served`, `events.refusals` |
| `h-v-memory` | `memory.points`, `memory.complete`, `memory.window`, `memory.heap-default`, `memory.memstats`, `memory.raft-groups`, `memory.no-audit`, `memory.latencies`, `memory.not-served` |
| `h-v-api-audit` | `audit.same-schedule`, `audit.readiness`, `audit.pinned`, `audit.quiet`, `audit.drain`, `audit.marker`, `audit.dimensions`, `audit.programs`, `audit.no-next`, `audit.step-volume`, `audit.step-total`, `audit.whole-total`, `audit.no-drop`, `audit.cost-reads`, `audit.not-served`, `audit.hold-each`, `audit.hold-last` |
| `h-v-replay` | `replay.corpus`, `replay.answers`, `replay.rate`, `replay.public-input`, `replay.signature`, `replay.not-served`, `replay.refusals` |
| `h-v-drive-events` | `drives.registration`, `drives.first-delivery`, `drives.role-kill`, `drives.handback`, `drives.refused-role`, `drives.revoked-role`, `drives.failed-requests`, `drives.resends`, `drives.replay-inflight`, `drives.bad-envelope`, `drives.unreadable-role`, `drives.event-exists`, `drives.no-loss`, `drives.not-served`, `drives.refusals` |
| `h-v-production` | `production.merge-build`, `production.cluster`, `production.durable-results`, `production.counts`, `production.profile`, `production.not-served`, `production.refusals` |

| Control run, copy or input | Expected failing clause ids, or `must_pass` |
| --- | --- |
| `runs/controls/h-v-job-no-such-digest.yaml` | `job.invalid-build` |
| `runs/controls/h-v-job-drop-listener-series.yaml` | `job.not-served` |
| `testdata/profiles-missing-axis.yaml` | `profiles.axes` |
| `runs/controls/h-v-profiles-coupled.yaml` | `profiles.axes`, `profiles.independent-offer` |
| `runs/h-v-events-drop.yaml` | `events.drop` |
| `runs/h-v-events-count-at-send.yaml` | `must_pass` |
| each store fault in `runs/h-v-events-faults.yaml` | `events.drive-faults` |
| `runs/controls/h-v-memory-skew.yaml` | `memory.points`, `memory.window` |
| `runs/controls/memory-late-response.yaml` | `memory.points`, `memory.window` |
| `runs/controls/memory-cut-memstats.yaml` | `memory.points`, `memory.complete`, `memory.window`, `memory.memstats` |
| `runs/controls/memory-gcsys.yaml` | `memory.points`, `memory.complete`, `memory.window`, `memory.memstats` |
| `runs/controls/audit-tenth-left-out.yaml` | `audit.step-total`, `audit.whole-total` |
| `runs/controls/audit-busiest-twice.yaml` | `audit.step-total` |
| `runs/controls/audit-pending-limit.yaml` | `audit.step-volume`, `audit.step-total`, `audit.whole-total`, `audit.no-drop` |
| `runs/controls/audit-skip-readiness.yaml` | `audit.readiness` |
| `runs/controls/audit-nojs-counted.yaml` | `audit.step-total`, `audit.whole-total` |
| `runs/controls/audit-nojs-apart.yaml` | `must_pass` |
| `runs/controls/audit-hold-30s.yaml` | `must_pass` |
| `runs/controls/audit-close-after-10s.yaml` | `audit.whole-total` |
| `runs/controls/audit-hold-3s.yaml` | `must_pass` |
| `runs/controls/audit-made-record.yaml` | `must_pass` |
| `testdata/api-audit-control-record.json` and its two copies | `must_pass` |
| the `foreign_secret` delivery of `runs/h-v-replay.yaml` | `replay.signature` |
| `runs/controls/h-v-drive-events-unknown.yaml` | `drives.event-exists` |
| `runs/controls/h-v-drive-events-reading-proxy.yaml` | `drives.handback` |
| `runs/h-v-drive-5cecedcd.yaml` | `drives.handback` |
| `runs/h-v-drive-1fe4920b.yaml` | `drives.failed-requests` |
| `runs/h-v-drive-a5fdab4c.yaml` | `drives.first-delivery` |
| a production record with a build identity left out | `production.merge-build` |
| a production record of builds of the harness's own commit, judged against the merge commit | `production.merge-build` |

<!-- envoyload:checks:end -->

Before a control runs, each leaf clause it must fail is expanded through the manifest's aggregate clauses, and `expect_fail` holds that exact expanded set.
A control whose patch does not apply, or whose build fails, is an infrastructure failure: it never satisfies its expected failure.
Run `git apply --check` on each patch before building its copy.

Short controls keep the main run's profile version, seed and planted fault, but offer only the load needed to expose it.
Their `expect_fail` also lists failures implied by shortening: `memory.points` for one memory step and `profiles.axes` for one doubled axis.
The MemStats controls change one server's `debug=1` answer before the run parses and stores it, so the stored file shows the plant.
They fail `memory.complete` and `memory.window` too, because a parser refusal leaves a required read incomplete.
Each of the two hold controls must pass, as a run with no hold does, so each names a `variant` whose clause passes only where the record shows its hold.
The pending-byte control drops every advisory, so its minimum volume and both totals fail; counting NOJS advisories in one step also fails the whole-run total.
Every unlisted clause must pass.

A clause that a control expects to fail must fail by the control's own fault.
`controlFaults` in `judge_control.go` holds, for each control and clause, the issues that its fault leaves and those that come with it.
Where one of the first is missing, or an issue of neither kind stands beside them, the clause reads incomplete and the control does not pass.
`events.drop`, `events.drive-faults`, `replay.signature` and `job.invalid-build` fail only where their fault shows and nothing else is wrong with its record, so they need no entry.
A new control needs its entry there.

#### The short runs

`testdata/short/runs/<name>.yaml` is a short run file for each committed run file that a Job runs, controls included: the committed file with less load, and store volumes of a size for it.
The records of these 36 runs are in the results bucket, in one folder, as `runs/<name>.tar.zst`: what the judge reads of that run.
They show that no value of a record can change without the judge noticing.

For each check, `TestEachValueOf…Counts` first judges the unchanged record against its own run file, which must pass.
It then changes one value at a time in the record, in the Job's record, in the run file together with `run.effective`, and in each stored part, and the judge must fail each time.
It removes, empties and changes each field once, fills each empty list, and drops, repeats and changes one row of each list; a value that stands in several places is also changed in all of them together.
`testdata/short/may-change.json` names each change that may pass, one a line: the check or the run file, the field, the kind of change and the reason.
A line excuses no other kind of change of its field and no other check, and a line that no record needs fails the test.
A change that makes no JSON fails the test too, because the judge never saw it.
`TestAShortRunFailsTheCommittedRunFile` judges the same record against the committed run file, where it must fail.
`TestARefusedStartOfARealRunIsLeftOutOnlyWhereItsSessionLostNothing` takes each condition of a refused registration away from the record of `runs/h-v-events.yaml`.

After a change of what the judge reads, or of a rule, sweep all of them with one command, in a Job of the build farm:

```sh
ENVOYLOAD_SHORT_RUNS=gs://<bucket>/<short runs folder> go test ./loadtest/envoyload -count 1 -timeout 120m \
  -run '^(TestEachValueOf.*|TestAShortRunFailsTheCommittedRunFile|TestEachShortRunHasItsRecord|TestARefusedStart.*)$'
```

With 30 CPUs the sweep takes about 30 minutes and holds 45 GiB at most, so give its Job 64 GiB. `h-v-events.yaml` and `h-v-profiles-axes.yaml` take most of it.
`ENVOYLOAD_SHORT_RUNS` also takes a folder of the machine. Without it these tests are skipped.

To make or replace a short run, run its file as a Job, save the Job's final record ("Running a run"), and from `packages/envoy`:

```sh
go run ./loadtest envoy-judge -check <check id> -bucket <bucket> -results-folder <folder> -run <run id> \
  -job-record <job.json> -keep <name>.tar.zst -run-files loadtest/envoyload/testdata/short
gcloud storage cp <name>.tar.zst gs://<bucket>/<short runs folder>/runs/<name>.tar.zst
```

`-keep` writes each part that the judge opens and no other, so the archive holds nothing that no clause reads.
Of the programs' output it writes the sizes and sums, in `sums.json`, and the lines that a drive's record cites, in `lines.json`, because the judge reads nothing else of it.
Of the Job's record it writes only the fields that the judge reads.
A record holds the names of its bucket and hosts, so it stays in the bucket and is never committed.
A record that lacks a field which the driver writes today is refused, so a new required field means making every short run again.
`controls/h-v-api-audit-hold-30s.patch` holds back 4% of the run's advisories at any load: `audit.hold-last` asks for 3% at least, and `runs/controls/audit-close-after-10s.yaml`, which loses them, must stay below the 5% that `audit.step-total` allows a step.

`go run ./loadtest envoy-judge -make-control-record`, from `packages/envoy`, writes the audit's made record and its two copies.
The record holds five steps of 2,000 advisories, each step equal to its change of `api.total`, and every other part of a complete audit run's record.
Its schedule is `runs/controls/audit-made-record.yaml`, which no Job runs.
One copy leaves the last 20 advisories of the last step out of the tally, and the other sets the timestamps of the 50 nearest the second step's end just past its boundary read.
Judge each copy beside the record it was changed from:

```sh
go run ./loadtest envoy-judge -check h-v-api-audit \
  -record loadtest/envoyload/testdata/api-audit-control-record-last-20-out.json \
  -copy-of loadtest/envoyload/testdata/api-audit-control-record.json
```

The judge judges that record first, and no copy passes where it fails.
It then reads the minimum of 2,000 advisories a step from that record, and every other clause from the copy.
The two must hold the same boundary reads of each server at each step, or `audit.step-volume` fails: one run's advisories never stand in for another's.
Judged alone, each copy fails `audit.step-volume`, as every record with a step under 2,000 advisories does.

`h-v-event-faults` is side A's whole events check, judged by side A's judge alone.
`events.timings` holds each event of the record's run file to its phase's list and records as `drives.event-exists` does.
`events.drop`, `events.count-at-send` and `events.drive-faults` take the planted faults from that run file too, so a planted fault that the record lost reads incomplete, never as none planted.
`events.count-at-send` passes when the planted fault's delivered count exceeds the distinct receipts in the measured window.
It reads both again: the count from the stored `/metrics` bodies of the window's start and of the comparison cut, the receipts from the phase's transcripts.
`events.drive-faults` works each store fault's comparison out again too, from the act, the committed read and the phase's transcripts, and believes neither `agree` nor `detected`.

Each of the three clauses holds the whole record of its fault, so an expected failure is the planted fault and nothing else.
The judge takes the fault through the driver's own steps again (`plantFault` in `judge_faults.go`), with the reads that the record holds in place of the cluster's, and a field that comes out otherwise makes the clause incomplete.
The reads have other accounts in the record, and the judge holds them to those:

- each send of a store fault to its own line among the phase's `request_answer` lines, by sender, target, answer and time;
- each message of a fault to the phase's `stored_messages`, and all that the drop fault counts to its `unfollowed_stored` too;
- the holder of a role, and the claim that moved it, to `recipient_changes.role_claims`;
- a session's way back and its resume point to its first registration after it was disconnected;
- the stream's age, duplicate window and first sequence to the `/jsz` pages of the steps;
- the builds and processes under a fault to `builds` and `programs`;
- each time to the one before it in the fault's order, and all of them to the phase's own times.

A delivery that a store fault's phase lost must be one that the fault removed from the stream.
A `count_at_send` read requires a complete raw `/metrics` body.
A refusal, empty body or body-read error fails the fault; a valid partial prefix is never a snapshot.
A build with `before_counters: true` reports each rule whose series it does not serve as `not_served`, which fails nothing; for every other build such a rule fails the run, by the `not-served` clause of its check.
Every check has that clause, and the build that decides is the one of the program that owns the series, never another program's.
A series is served only where the program that owns it answers a sample of it at the run's start: its `# TYPE` line alone, or another program's sample of that name, serves nothing.
A build that answers `/metrics` with 404 serves no series, so each rule that reads its series is `not_served`.
A fixed map gives each series of the rules file its program: each `envoy_probe_*` series is the probe's, every other series the listener's.
A rule whose every series belongs to a program the run file does not start is `not_run`, with the `program` it needs: no rules file that Prometheus loads holds it, so it can never fire, and the record still lists it.
A rule that reads a series of a program the run starts is evaluated: a listener series absent from the build at the head still makes its rule `not_served`.
The judge renders the committed `alerts/delivery.rules.yaml` with the run file's programs and overrides, as the evaluator does, and holds the record to each rule of that render, once, and to the render's SHA-256.
It works each rule's status out again from the stored `/metrics` bodies of the run's start, so an evaluator that says `served` proves nothing.
The run file's programs alone decide `not_run`, never a scrape: the clause passes a `not_run` rule only when the run file starts no program of its series.
It is incomplete for a rule that Prometheus did not evaluate or whose evaluation ended in an error.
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
Its `seven_day_reading` holds that reading: `from` and `to`, the times it covers, at least 7 days apart, and `source`, the document that holds it.
A version that is not marked `provisional` and has no `seven_day_reading` is refused at load.
`TestEveryCommittedProfileVersionHoldsEveryAxis` loads every committed version and names each axis a version lacks.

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
    construction: <the block that every version holds, described below>
    axes:
      live_sessions: {value: <n>, source: <section of the reading>}
      session_starts_and_ends_per_min: {value: <n>, assumed: <basis>}
      stored_per_s_by_family: {value: {<family>: <n>}, source: <section>}
      recipients_per_message_by_kind:
        value: {<kind>: [{recipients: <n>, share: <fraction>}]}
        service_mean: {value: <independent service-recipient mean>, source: <section>}
        assumed: <basis for the physical distributions>
      registrations_per_s: {value: <n>, source: <section>}
      topics_per_session: {value: [{topics: <n>, share: <fraction>}], source: <section>}
      roles_held: {value: <n>, source: <section>}
      role_sends_per_s: {value: <n>, source: <section>}
      webhook_deliveries_per_s:
        value: {<route>: {<event>: <n>}}
        github_busiest_minute: {value: <arrivals>, source: <section>}
        source: <section>
      burst: {value: <stored messages>, two_minute_per_s: <rate>, source: <section>}
      question_map_per_s: {value: 85, source: <section>}
  - name: r1-2026-12-14
    provisional: false
    built_from: <the reading the version was built from>
    seven_day_reading: {from: 2026-12-14T00:00:00Z, to: 2026-12-21T00:00:00Z, source: <document>}
    axes: <each axis, as above>
```

Each axis holds `value` and exactly one of `source` and `assumed`.
`rules` holds for every version: `ten_times` multiplies each axis by `multiplier` but the axes in `keep`, so the recipient and topic distributions stay.
A file whose `keep` is not those two axes alone is refused.
Each stress profile starts from the ten-times profile, and a stress `multiplier` of 1 or less is refused.
`fanout` multiplies `session` and `service_durable` recipient counts by its `multiplier` and keeps the `role` distribution unchanged: a role has at most one holder.
`topics` multiplies topic counts by its `multiplier`.
`envoy-profiles show -scale` names them `10`, `fanout` and `topics`, beside `1`.

The provisional baseline uses 14.31 stores/s, 30.62 GitHub arrivals/s and 21.25 registrations/s from the measured peak hour.
Its transported W24 quantities and causal allocation factors retain their `assumed` labels; they are not new measurements.
Every version must hold a `construction` block: the four modeled projects, role outcomes, direct-send rate, notifying and non-notifying event partitions, independent-axis allocation factors and periodic-source timing assumptions.
The physical service-recipient histogram comes from full-subject filter matches.
Its comparison target remains the independent sourced `service_mean`, 1525/338, rather than the mean achieved by that construction.
An older profile without `service_mean` compares against its declared histogram mean.

The GitHub busiest-minute input is 3,461 arrivals, independent of the 1,798-store burst and 29.96 stores/s two-minute burst.
The doubled-webhook phase uses 6,922 GitHub arrivals in its busiest minute; other independently doubled phases retain 3,461.
Standard ten-times and both derived stress profiles use 34,610.
The observed result is `phases[].offered.github_busiest_minute`, counted from actual GitHub request starts in minute buckets anchored at the steady window's start.
It is a component of the webhook axis, not a twelfth axis or a count of stored notifications.

A steady window must store at least its two-minute burst, and each minute must hold the stores whose times the construction fixes: those of the kept roles, the listeners' ready records and the rate reports.
One construction plans every step, and it refuses an infeasible window with its available and required store counts.
At the provisional profile the shortest accepted window of whole minutes is 5 minutes, at one and at ten times.
Lengthen the window: a lower burst or fewer stores would be another profile.
For a phase with an axis multiplier other than 0 or 1, the render also builds its schedule and checks the planned axes.
For other phases, a refused window ends the run after its servers start and before any load.
`TestEveryCommittedRunHasAFeasibleSchedule` builds the schedule of each phase and step of the run files and the controls without a cluster, and fails where a second of a ramp asks for more than the busiest second of its steady window.
`TestTenTimesAndStressScalesHaveFeasibleSchedules` covers the `10`, `fanout` and `topics` scales.
Run the committed-run test on a changed run file under `runs/` before its Job.

### The axes and their measures

The run measures each axis from the harness's own record over a phase's steady window, from the ramp's end to the end of its schedule, never from a program's metric, and writes it under `phases[].offered` of `results.json` by the axis's name.
What the system accepted of each is in `phases[].load` ("The load and the events").

| Axis | Value in the profile | Measure in the record |
| --- | --- | --- |
| `live_sessions` | sessions | the mean of the 10-second counts of the simulated sessions the harness holds registered |
| `session_starts_and_ends_per_min` | starts a minute, and ends a minute alike | `starts` and `ends`: session starts and session ends a minute |
| `stored_per_s_by_family` | messages a second by subject family | the harness's own ordered consumer on the stream, each subject given its family by `eventline.SubjectFamily` of the build under test; it sees each stored message, delivered or not |
| `recipients_per_message_by_kind` | distributions by recipient kind and an optional independent `service_mean` | each kind's eligible-recipient total divided by every in-window store, including stores with no recipient of that kind |
| `registrations_per_s` | registrations a second | registrations a second |
| `topics_per_session` | a distribution | the mean of the topics each registration names |
| `roles_held` | roles | the mean of the 10-second counts of the roles the harness has claimed for its simulated sessions |
| `role_sends_per_s` | role sends a second | role sends a second, counted where the request is made, so an event's and a drive's are among them |
| `webhook_deliveries_per_s` | deliveries a second by route and event, plus an optional `github_busiest_minute` | actual request starts by route/event and the largest steady-window GitHub minute |
| `burst` | stored messages in the busiest minute | the stored messages of the busiest minute |
| `question_map_per_s` | requests a second | question-map requests a second |

`phases[].offered.keep_alives_per_s` is no axis: it is the sessions' own keep-alive registrations a second over the same window ("The session driver").
`registrations_per_s` and `topics_per_session` leave them out, so they measure the profile's axes, and the two rates together count every registration of the run's sessions answered in the window.

Scheduled family publications use the family's carried subject prefix, including the private direct-send lane and the agent exception sublane.
The ordered observer classifies the resulting stored subject, not the scheduled family label.
Each followed-topic publication stores one identity that every matching session consumer reads.
Direct and role API sends are separate actions; a recipient list never creates another publication.
The executable construction names each subject, caller, initial follow list, registration replacement and synthetic service filter before load starts.
An unresolved construction, or one whose actual topic matches cannot produce its planned recipients, is refused before execution.

The causal construction distinguishes API actions from the stores they produce.
Kept-role sends include the shared wake, kept copy, forward and cursor effects; session ends include resume effects.
Periodic listener and Dispatch publications remain observed effects, not synthetic duplicates.
A refused role's exception follows the core NATS role lane and is not a notification-stream store; its publication still consumes resources.
The observer records the actual stream configuration and every stored subject, including any unexpected family.
State residuals use a complete admitted `PROFILE1` message with coherent sequence and source identity.
One synthetic daemon serves the whole run, configured once and advanced by contiguous sequences across phases, because Dispatch spaces whole reads one minute apart and a setting write resets the starting cursor without resetting that interval.
Each phase's terminal state must reach Dispatch's admitted event cursor inside that phase's measured window; an acknowledged publication alone proves no admitted state.
Each publication waits for its stream acknowledgement before the next source commit.
Final-minute publications leave an in-window drain reserve; admission or delivery that misses it fails rather than moving effects beyond the window.

The independently doubled-webhook construction assumes that eight of its 15 Slack callback attempts are retries of seven original callbacks.
A retry preserves the original body, nonempty event identity and subject, is signed again at its send time, and follows the original within the stream's actual duplicate window.
Every retry still performs HTTP, normalization and publish work, even when JetStream deduplicates its store.
The retry allocation is provisional, not a measured production retry fraction.

Session recipients include a sender whose own consumer follows the stored subject.
Role and legacy fan-out echo refusals remain skipped outcomes, not client receipts.
A service recipient comes from actual consumer-list observations, not the schedule's intended readers.
Its consumer must exist by the message's storage time, match the full subject in a read during that UTC minute, and have an in-window delivered stream position at or above the message's sequence.
The retention durable `keep-to-max-age-g<gen>`, unread consumers, session consumers and the independent observer add no service recipient.
An API sample uses each page or direct reply's timestamp; a server-kill sample uses each survivor `/jsz` page's completion time.
Incomplete samples add no eligibility evidence.

`phases[].service_consumers` keeps each observed non-session consumer lifetime, keyed by name and exact creation time, with its sample count, first and last read, observed filter union and maximum delivered sequence.
Each lifetime's `eligible` count and per-reason `excluded` counts partition the phase's stored messages, including filter mismatches.
The raw consumer reads retain the minute-specific filters and positions; the summary's filter union is not an eligibility test.
Synthetic service durables use explicit full-subject filters and read and acknowledge their own delivered messages.
A causal phase binds each real service role to its observed consumer and creates distinct filtered replicas only for missing reader roles.
It records creation, delivered positions and retirement; before the next phase, it retires only the replicas it owns.
Carried sessions remove dropped follows and register their replacement list under one registration turn, so the recipient ledger does not substitute an intended topic list for an accepted one.

Between causal measurement windows, the driver freezes the completed phase's comparison before releasing its initial and fresh role claims.
Each release uses the actual holder's client instance, retains the listener's removal and refusal outcomes, and confirms vacancy from the system's role state.
An unresolved release stops the run before the next population is prepared.
Shared sessions carry into the next phase, whose normal setup registers its concrete follows and claims its own roles.
The final successful phase keeps its live sessions and initial claims for the final observer hooks and workload cut.

An axis scales alone when the planned load meets its multiplied target and keeps every other axis within 20% of its own target.
The render computes this comparison for explicit `axes`; it leaves `scale`, `steps` and the two stress profiles unchanged.
It changes no schedule: an unsupported multiplier is refused before the Job is written.
The driver does not repeat this check, so the coupled-axis control can still run its patched schedule and fail the judge.
A multiplier of 2 on a distribution axis doubles each value, so its mean doubles and its shape stays.
The provisional construction uses these allocation factors at 2:

| Doubled axis | Planned allocation |
| --- | --- |
| `stored_per_s_by_family` | Each stored family uses 1.68 times its baseline budget, within 20% of the doubled target; role sends use 1.16 times their baseline rate. |
| `recipients_per_message_by_kind` | Legion, Dispatch, session-resume and other stores use 0.815 times their baseline budgets; GitHub, Slack and kept stores stay unchanged. Agent stores rise about 5.9%, and role sends use 1.185 times their baseline rate. The largest planned move of another axis is 18.5%. |
| `webhook_deliveries_per_s` | Fixed notifying GitHub events use 1.62 times their baseline arrivals, while the GitHub store budget uses 1.18 times its baseline. |
| `session_starts_and_ends_per_min` | Resume stores use 1.1 times their baseline budget; each session end produces one resume store. |

These factors hold each other axis within 20%, not exactly at its baseline value.
Other factors are accepted wherever the computed plan meets the same rule.
The refusal tries raised factors `10`, `5`, `4`, `3`, `2`, `1.5`, `1.25`, `1.1`, largest first and no larger than the requested factor or 2.
For a reduction it tries `0.1`, `0.25`, `0.5`, `0.75`, `0.9`, smallest first and no smaller than requested.
It reports only a factor whose plan passes in that phase, not an unmeasured continuous limit.
Each session's registration interval is the live sessions divided by the registrations a second.
Recipient counts come from the concrete subject and the sessions' actual follows, not from extra sends to the requested recipients.
`TestEachAxisScalesAloneAndLeavesTheOthers` builds the schedule of each phase of `runs/h-v-profiles-axes.yaml` and holds what it offers to the committed values, with the phase's own axis doubled, within the 20% that the judge allows the run.

The question-map route is `GET /api/v1/references/questions` with a person's credential, or its successor where the build under test answers the first with 404 (the route probe, "Results").
The first version's 85 requests a second is the measured rate; the polls route mix of `loadtest/routes-polls.txt` (64.2 a second) is its cross-check.

The load assumes that every session settles each message it is delivered: each session a schedule or a `register` event starts is a settling one ("The session driver").
No reading of production gives a standing share of `nak` or `progress`, so no profile holds one.
The events and faults that need another answer plant it ("The event catalogue").

### Comparing a version with a traffic reading

```sh
go run ./loadtest envoy-profiles compare -version <version> -traffic <traffic.json>
go run ./loadtest envoy-profiles show -version <version> -scale 10
```

`compare` reads a traffic reading's `quantities`, whose entries each carry `id`, `value`, `unit`, `window`, `source`, `command` and `object`, one entry for each quantity and statistic.
For each axis it takes the entry this table names, and names each axis whose value differs from it by more than 20% (for the two distribution axes, by the statistics their entries give).
`testdata/traffic-one-axis-25.json` is the form it reads.

| Axis | Traffic entry |
| --- | --- |
| `live_sessions` | T5, peak-hour maximum |
| `session_starts_and_ends_per_min` | T6, peak hour |
| `stored_per_s_by_family` | T1, peak hour, by family |
| `recipients_per_message_by_kind` | T3 distributions, or a sourced scalar mean by kind; `service_mean` is independent of the physical histogram |
| `registrations_per_s` | T10, peak hour |
| `topics_per_session` | T7, the distribution |
| `roles_held` | T8, peak-hour maximum |
| `role_sends_per_s` | T9, peak hour |
| `webhook_deliveries_per_s` | T14 peak-hour rates by route/event, and T14 busiest-minute entries of the route `github` alone when declared |
| `burst` | T1 or T14 busiest-minute entries whose unit is `stored_messages` |
| `question_map_per_s` | T21, peak hour |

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
An upload that ends in a lost connection, a 408, a 429 or a 5xx may have been stored, so the driver sends the same bytes again under the same condition, three times in all.
A 412 is then taken as the write only where the stored object has the size and the MD5 of those bytes; the record cites the stored generation.
Other bytes under that name are refused, and no object is overwritten.

| Object | Written | Holds |
| --- | --- | --- |
| `pod-started.json` | once, by the driver container's script, before it asks for the harness's source | `$defs.pod_started` of `testdata/results-v1.schema.json` |
| `pod-failed.json` | once, by that script, when it exits non-zero | `$defs.pod_failed` of `testdata/results-v1.schema.json` |
| `started.json` | once, before any build | `$defs.started` of `testdata/results-v1.schema.json` |
| `events-<n>.jsonl` | from `events-0.jsonl`: one part for an immediate observation, and bounded parts for replay deliveries and step-end request/session timings ("Event parts") | the observations, one `$defs.event_part_line` a line |
| `reads/<sequence>-<server>-<path>` | at the end of each step, and after each consumer sample's timed read | each R4 read's raw answer ("Step reads"): the heap profile and its `debug=1` text, `/varz`, each `/jsz` page, `/raftz`, `memory.current`, `memory.stat`, `io.stat`, `io.pressure`, `diskstats` and each `/subsz` read, named by the run's six-digit read sequence, the server and the read's monitor path or cgroup file with each `/`, `?` and `&` written `_` (`reads/<sequence>-nats-0-_raftz`); and each answer a consumer sample stored ("R3: counts, times and reads"): `cluster-consumer-stream-names.json`, `cluster-consumer-stream-info.json`, `cluster-consumer-list-<stream>-offset-<n>.json` and `cluster-consumer-info-<stream>-<consumer>.json` for each answered send, and each `/jsz` page of a kill window's sample, and each `/varz` of a restarted server it read, under its server's name |
| `audit/<server>/…` | in the audit run | its `/subsz` readiness reads, its quiet, step and drain `/varz` reads and its system-account answer |
| `audit-subjects.json` | at the audit run's end | the tally by whole API subject |
| `output/<instance id>/<stream>-<n>` | while each child runs | its stdout or stderr, part by part ("Process output") |
| `metrics/<instance id>-<n>.prom` | at each scrape the record cites | a program's raw `/metrics` answer |
| `artifacts/<path>` | after an external test's child exits, or during a load run's shutdown evidence | each expected artifact; for load, each existing NATS server log as `artifacts/<name>.log` |
| `results.json` or `failed.json` | once, last of the driver's objects | the end record, `testdata/results-v1.schema.json` |

The script that starts the driver fetches the harness's source, applies its controls and compiles it first, so a pod can fail before the driver writes anything.
`pod-started.json` names that attempt all the same: its `run_id`, `status: started`, `started_at`, `attempt.pod_uid`, `job`, and the run file and harness commit the Job named (`run.file`, `run.file_sha256`, `harness.commit`), each under its name in `started.json`.
`pod-failed.json` holds the same identities with `status: failed`, `attempt.started_at` and `attempt.ended_at`, the script's `exit_code`, the `stage` it was in (`inputs`, `source`, `controls`, `compile` or `driver`) and one entry of `failures`, of kind `pod`, whose `detail` names the stage, the exit code and the command as the script writes it, with no value expanded.
A driver that exits non-zero leaves one too, with `stage: driver`, beside the end record it wrote, if it wrote one.
A pod killed outright leaves no `pod-failed.json`.
The script writes each under the same condition, that no object of its name exists, and takes a 412 as an earlier try of the same upload, since nothing else writes under the pod's UID.

### Attempt states

| Row | State | Event | After |
| --- | --- | --- | --- |
| A1 | none | the driver starts | `started.json`, before any build |
| A2 | started | the driver records an immediate observation or drains a batch of recorded observations | one more `events-<n>.jsonl` |
| A3 | started | a build cannot be fetched (a digest that does not exist) | `failed.json` with the build's error, `status: failed` and `load_offered: false` |
| A4 | started | the workload ends and every child output and finalizer has finished | `results.json` with `status: complete`, written once, only after the final `process_output` manifests and the finalizers' verdicts; a drain, EOF, flush or finalizer that fails or passes the bound writes `status: incomplete`, never `complete` |
| A5 | started | the pod is killed (memory, the deadline, a lost node) | no end object; once the Job's conditions read `Complete` or `Failed`, the judge reads the attempt as killed, which fails the check |
| A6 | killed or failed | the Job retries the pod | a second attempt under a new pod UID; the judge reads the newest attempt and names each earlier one |
| A7 | started | the attempt's deadline is 300 seconds away | the driver starts no further observer preparation, build, setup, command or phase, ends the one running, runs the same finalization inside that reserve and writes `results.json` with `status: cut_short`, which fails the check; a step the cut finds before its clock writes no phase, and a `cut_during_starts` failure names it with how many of its sessions had started and how many it carried |
| A8 | started | a load run writes no event part for 10 minutes ("The progress watch") | the driver ends the run at once, runs the same finalization and writes `failed.json` with `status: failed` and the `workload` failure `no progress for 10m0s`; its driver exits non-zero, as at every failed attempt |

A pod that failed before its driver started leaves a folder with neither `started.json` nor an end record: `ReadAttemptState` gives that attempt the time of its first object, and reads it as killed (row A5) once the Job has ended.
The Job gives the pod 300 seconds after `SIGTERM`, derived from `DeadlineReserve`, to stop its workload and write the end record.
The 120-second finalization bound starts at the workload cut, not at the signal.
A node removed before the driver finishes can leave no end record; once the Job ends, that attempt is killed (row A5), never a passing run.

`complete` says that the attempt ran and stored its evidence; the judge decides each clause.

Every status but `complete` lists its reasons in `failures`, each with a `kind` and a `detail`.
Every load record in `results.json` keeps all load sections.
An unobserved cluster is `null`.
The schema permits that only for `cut_short`, `incomplete` or `failed` with `load_offered: false`.
Preparation retains each server or stream it observed before a cut or failure.
A collection is empty only when no work of its kind began.
Records that completed or offered load retain the strict observed-cluster schema.

The judge takes nothing from the record that the record should be held to.

- `ReadEndRecord` refuses a record that gives a member twice, in the same letters or in others, or does not hold `testdata/results-v1.schema.json`, before any clause reads it, and names each field that the record lacks. The keys of a map, such as the subjects of `unfollowed_stored`, may differ in their letters alone, and none may be given twice.
  The record of an older harness is refused in that way.
- The judge program holds the committed run files, and a record names its own (`run.file`).
  The phases, steps, events, faults, programs, servers, scale, duration, seed and profile version that a check expects come from that file.
  A record whose effective run differs from it fails, with each difference.
  `h-v-api-audit` holds each step to `runs/h-v-memory.yaml` too, and the seed, builds, programs, session shares and NATS settings of its run file.
- A clause works out each count, time and comparison again from the record's frames, registrations, log lines, reads and event parts.
  `load_point`, `within_5s`, `minimum_met`, `within_tolerance`, `shown`, `agree`, `detected`, `excess` and `fault_seen` are the driver's own, and no clause passes on one.
- What the record says of one moment is held to each other place where the run shows it.
  A drive's reads are held to its phase's transcripts, stored messages, calls and role claims and to the programs' output, a planted fault to the transcripts that its own code reads again, and the audit's tally to its stored counts by API subject.
  A difference fails the whole record and not one clause, so no control passes with it.
- The evidence of an event is held to the run too (`judge_copies.go`).
  Each registration, receipt and stored message that an event keeps is its phase's own row, in the phase's order and from the phase's first row of the event's sessions on.
  A copy goes on at least to the last row on which the event's counts and times rest, and to the last row from before the event began.
  For the registrations of `slow_recipients`, `absent_recipients` and `revoke_credential`, and the receipts of `absent_recipients`, no number of the event names a later end: such a copy can lack rows from during the event, which the judge reads from the phase's own list.
  What the event says of a process, a server or a refused send is held to that process's output, the cluster's servers and the stored answers.
  Its `params` are those of the run file, its `load_errors` and `hand_over_errors` are counted again from the stored `load_error` lines that name it, and each of its `harness_reloads` ended just before the revocation that it made.
- Every run but one of `variant: invalid_build` fails where its Job did not complete, a control's too, and every run fails where the Job ran more pods than storage holds attempts of.
- What a run owes is worked out from its run file and this repository, never from what the record lists: each axis and family of the profile, each build at the commit or digest asked for, each rule of `alerts/delivery.rules.yaml`, and each `/metrics` answer of the run's start, whose stored body says which series the build serves.

`TestEachValueOf…Counts` holds that rule on real records ("The short runs").

### The progress watch

A load run's progress watch (`watchProgress`) ends the run once it has written no event part for 10 minutes (`progressBound`): no process sample, no progress event and no other event ("Event parts").
It ends the run at once, failed, with the reason `no progress for 10m0s` (row A8), so the Job runs the run's next attempt as for any failed attempt.
Outside its schedule, whose sampler writes a process sample each 10 seconds, a step writes a progress event (kind `progress`, `StepProgress`) each 30 seconds in which it finished an operation (`reportProgress`), so a step that finishes one a minute writes one a minute at least.
Each holds the step's phase and index, its stage (`preparing`, `settling` or `recording`), the sessions it starts or carries before its clock and how many it has (`sessions`, `sessions_started`), the sessions it stops before its clock and how many it has (`stops`, `sessions_stopped`), and how many operations it has finished (`operations`): each such start, carry and stop, and each poll of a wait.
None of a step's reads that reports nothing lasts past 5 minutes, a planted fault's finalization (`faultFinalizeBound`, 90 seconds) the longest, so the watch ends no run that progresses.

### Finalization

Every run ends the same way, inside one 120-second bound that counts from the workload cut and lies within the 300-second deadline reserve; `finalization` in the record gives each step's time.
The stop of the listeners, the last event parts, the upload of each child's output, shutdown-evidence collection, artifact uploads, finalizers and successful end publication share that deadline.
`started.json` and the `failed.json` of a failed build, which follow no cut, each have 120 seconds of their own.

1. Keep the settled workload cut: the metrics, taps and transcripts as the phase's fence left them.
   The driver records the cut (`workload_cut_at`) once the hooks of `before_end_stop` return, after every observer's settle, and before the sessions end and `run_end_stop`; a run that ends before then records its cut when its work ends, before it stops what it started.
2. Stop the measured programs and the workload's producers, every remaining listener among them (`run_end_stop`), while any start hold of a control still denies.
   Keep the NATS servers, the audit subscriptions and the capture of shutdown evidence running.
3. Collect each listener's Wait result, both of its output EOFs and its spool flush.
4. Finalize every `process_output` manifest.
5. Complete the shutdown evidence: run all `programs_stopped` hooks, then close the observer connections that send JetStream API requests the audit counts.
6. In the audit run only: the drain, the last reads and the markers of the API audit tally, so that the API calls of the shutdown fall inside both of its totals.
7. Run each finalizer in order on the completed evidence, the recorded workload cut and a detached snapshot of the load sections after shutdown evidence refreshed them; each returns its verdict record for `finalizers`.
8. Write the one `results.json`.

A timeout, a missing Wait result, EOF or flush, or a capture error makes the record `incomplete` or `failed`, and no finalizer's admission runs on incomplete evidence.
If a listener stop fails, `run_end_stop.listeners` retains every listener already signalled, including one whose wait failed; it is an empty array when none was signalled.
After the bound, the supervisor ends each upload of a child's output that still waits on storage, and each child it owns by its exact process id.
An already-timed-out finalization can publish its failure once under a separate deadline, 300 seconds from the workload cut or the attempt's deadline, whichever is first.
A failed or stalled end publication returns its error, and the driver begins no second publication after it; the repeated uploads of one publication stay inside its deadline.
Load shutdown evidence stores each existing NATS server log byte-for-byte as `artifacts/<name>.log`, with its size, SHA-256 and object generation in `execution.artifacts`.
The shutdown hook artifact `artifacts/driver-programs-stopped.json` records the moment, phase, start and end, and each hook's observer, start, end and error, for audit and non-audit runs.
This collection runs under the same finalization bound after child output is final, including when workload preparation or a sample failed; it does not depend on observer-finalizer admission.
It snapshots the file while the NATS server still runs, so it does not claim to include later server output.
An unreadable or unstored existing log is a finalization failure, with its path in `execution.missing_artifacts`.

### Process output

The supervisor opens each child's stdout and stderr pipes before it starts the child, and streams their bytes, unfiltered from byte 0, into contiguous numbered parts under `output/<instance id>/`.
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
- **Each build under test, apart from the harness:** what the run file asked for (`commit`, `digest` or `baseline`), the drive that alone starts it (`drive`), where one does, the resolved commit or digest, tags, linker flags, test build flags, controls, settings, `before_counters`, the relay log setting, the binary's SHA-256, the build's error, and `served_series`, the listener's served-series list at a commit, which only a run that selects an observer other than `core` writes ("The observer driver handle").
- **Each process generation:** the program map ("Programs and their identities").
- **The cluster:** the NATS server version, the chart archive's path and SHA-256, the rendered configuration's SHA-256, each server's name, id and loopback ports, and each account with whether it has JetStream.
  `cluster.streams` holds what each server's `/jsz` lists at the end of the last step: for each stream on each server, how many servers its raft group names, the answering one included, with the page that lists it.
  `job.replicas` and `production.cluster` pass only where each server lists each of those streams with three.
- **The profile:** each phase's version, whether it is provisional, its scale or steps, its axis multipliers and the run's seed, under `phases[].profile`.

### The routes each build serves

At its start the driver asks each route the run uses of each build but the probe's, which serves `/metrics` alone and starts after this route probe, and records it in `routes` with its answer.
A route a build answers with 404 is not served.
The question-map route has two forms, and a build that serves either lacks no route.
A workload or event that needs a route its build lacks is recorded in `not_run` with the route; that fails no run of a build with `before_counters: true`, and fails any other.

### R3: counts, times and reads

A delivery is one pair of a stored message and one of its eligible recipients, which the harness computes from its own session, topic and role state.
That state is the one of the moment the stream stored the message: the harness keeps each follow, each role claim and each role hand-back with the time it asked for it and the time the listener accepted it.
A follow that changed later neither adds nor removes a delivery.
A message stored between the asking and the accepting can rightly reach the session or not: with a receipt it is delivered, and without one it is undecided.
A call that the listener refuses or does not answer settles nothing: the follows that it asked for stay unsure until a later registration is accepted.

A role message is owed to one session at a time.
It is first owed to the session that holds the role when the stream stores it, or to the session whose own subject carries it while that session is claiming the role.
A session that takes the role before the message's keep time ends (one hour, or the time that the message names) is owed it next, through the listener's forward.
A former holder is owed nothing that is stored after the next claim was accepted, and a message's own sender is owed none.
A receipt by any session that was owed the message, of the message itself or of a forward to it, is its receipt.
A message that one of them had longer than the settle bound to read, and did not receive, is lost, whoever took the role later.
Whether a session was away is asked of the last session that was owed the message, never of an earlier one.

The harness links a takeover's kept copy to the message it copies, by the stream sequence in its stored message id, then links its dedupe key to the next holder's forward, through every later move of the role.
Only a transcript receipt proves delivery; storing the kept copy alone does not.
A message on a kept lane that a listener cannot read (`Unreadable`) is owed to nobody: the listener ends the copy with an ERROR line.
The judge takes that mark only where the `kept_lane_error_line` of `unreadable_role_frame_kept` names the message's stream sequence.
The original message and its forward remain distinct physical stores, so the next holder's receipt of the forward satisfies both deliveries, and a missed forward leaves both lost.
A message that the stream holds on the kept lane alone, since no session held the role or the listener could not read its claim, is owed to the role's next holder too.
Where its forward is stored in the same measured window, only the forward counts, so that it counts once.

`sessions_test.go` and `history_test.go` check these rules: the second plays random short histories through the driver against a stand-in for the listener, and compares the count with a simple one that reads only what the stand-in saw, and with the judge's count from the stored record.

| Field of each phase | What it counts |
| --- | --- |
| `counts.stored` | the messages the ordered consumer saw stored, delivered or not |
| `counts.eligible` | the deliveries the harness owes |
| `counts.delivered` | the deliveries with at least one receipt in a transcript, a session that went absent or was revoked later among their recipients |
| `counts.delivered_twice` | the deliveries whose recipient received a second frame of the message |
| `counts.lost` | the deliveries with no receipt by the settle that are neither absent nor undecided; a stored message no transcript received is lost, never left out |
| `counts.absent` | the deliveries with no receipt that were owed to their recipient only once it had gone, from when the run made it absent or began to revoke its credential, and the role messages whose role no session holds any more |
| `counts.undecided` | the deliveries with no receipt that can still be right: `follow_changing`, the message was stored while the listener was changing what the recipient follows; `role_changing`, a claim of the message's role or a hand-back of it got no answer, and the delivery has one outcome if the listener carried the call out and another if it did not; `recipient_left`, the recipient went within the settle bound of when it was owed the message, and received no later message, which it would only receive after this one; `forward_late`, the role's next holder was owed the message less than the settle bound before the count; `sweep_due`, the kept message waits for the listener's sweep of the kept lanes, which runs every 5 minutes. `delivered`, `lost`, `absent` and `undecided` add up to `eligible`, which `events.no-loss` checks |
| `counts.gaps` | the gap notices, counted as the client reads them |
| `counts.storage_to_receipt` | the time from storage to each first receipt of a message of the profile's own traffic: p50, p99 and max; each event sums up its own messages beside it, in `own_messages` |
| `lost_deliveries` | each delivery `counts.lost` counts, as that count counts it: the session, and the stored message's `stream_seq`, `subject` and `stored_at`; empty where it counts none |
| `unowed_receipts` | each message a session received by the settle that the harness did not owe it, in the same form: a fault of the harness's record of who follows what, or a delivery the system should not have made |
| `role_forwards` | each role message of the measured window whose kept copy the listener forwarded: its `stream_seq`, `subject` and `stored_at`, the `session_id` it was first owed to, and each of its `forwards` to a session that held the role by then, in stream order, with the session, the `stream_seq` and `counted`, whether the phase counts the forward as a delivery of its own too; a receipt of a forward is a receipt of the message |
| `stored_messages`, `unfollowed_stored` | each message of the measured window that a session was owed or received or that the harness sent for control, whole, and the count of the others by subject |
| `unreadable_messages` | the stored messages the harness could not read, which no count holds; `events.counts` fails a phase with one |
| `settled_at` | when the step's drain and settle ended; `null` where the step ended before them, as at a failure, so its counts hold what was owed at `comparison_cut_at`, not what was lost, and `events.no-loss` reads them as incomplete |
| `comparison_cut_at` | when the step took the transcripts it counts |

**The judge counts each phase again from the record's raw rows.**
Beside `phases`, `recipient_changes` holds the harness's own record over the whole run: `follows`, each call that changed what a session follows; `role_claims`, each claim and each hand-back of a role; and `absences`, each time in which a session read nothing.
Each row has the time the harness asked and the time the listener answered, `null` for a call that it refused or did not answer.
From these rows, a phase's `stored_messages` and its transcripts, the judge works out every count and list of the table above but `unreadable_messages`, and fails a phase whose record says anything else.
No subject of `unfollowed_stored` may be one that a session had followed by the phase's cut, or a session's own lane (`notifications.agent.*`): the driver lists each message on such a subject, so one that is only counted there would be a loss that nothing shows.

**"Received" has two rules, since the two counts answer two questions.**
`counts.delivered` and `counts.storage_to_receipt` say what the session's client had, so they take a frame from when the client had it (`ReceivedAt`), whether or not its answer went out, and a slow session's wait to answer is no part of the time.
`count_at_send` sets the listener's own counter beside the transcripts, and the listener counts a message once a `received` or a `done` for it arrives, so there a frame counts only where such an answer went out, from when it was sent (`CountDistinctReceipts`).

Every duration is in milliseconds as `count`, `p50_ms`, `p99_ms` and `max_ms`; with no sample the three statistics are `null`, never 0.
The record holds each value below, and the last column names the event-part lines that hold each value or the records it comes from ("Event parts").
`r3_summary`, the line written when the workload ends, holds the aggregate fields of the table except `replay.answers` and `faults`, with references to the individual observations' parts.
The harness writes each individual request or session timing once in the event parts; `results.json` keeps the aggregates and part references, not another list of those timings.
Each session's registration answers and frames are kept whole in its phase's `registration_transcripts` and `recipient_transcripts` in `results.json` ("The session driver").
`stored_rows` cites the event parts that other sections come from: the `route_probe` line, the `event` line of each event, fault and drive, and the part that the driver writes last, with the `consumer_count` line of each consumer read, the `kv_sequences` and `fetch_times` lines of each step and the `process_samples` line of each process.
The judge holds `routes`, `events`, `faults` and `drives` to those lines, and works `consumer_reads`, each phase's `kv_writes_per_s`, each step's `fetch` and the peak and end values of `processes` out of them again, and each step's `publish_ack` out of the phase's `request_answer` lines; a record that differs fails.
It also holds each phase's `service_consumers` to the phase's window and stored messages, each stop to a registration of its client, and each follow and stop in `recipient_changes` to one registration or stop.
It works each kind of `stream_reads` out again.
`listener`, `service` and `stand_in` come from `service_consumers`: the first deliveries are at least the `eligible` messages, and at most those with the `unread` ones, which a consumer can still take between the last read of the comparison and `stream_reads_through_at`.
`session` comes from the phase's registrations, stops, frames and stored messages.
In a phase with no event and no fault it is exact, but for each lost or undecided delivery and for each consumer that ended between `ramp_end_at` and the first consumer read after it.
Beside a drive, a planted fault or `nojs_requests`, the sessions' numbers may be 10% outside of that.
Beside any other event the transcripts give a lower bound alone, less 10%.
A relay that starts again keeps its session's consumer, and only the unconfirmed messages come back: NATS counts each as a second delivery, and the relay numbers it from 1 again.
A role message that the role's next holder took can come a second time to the relay of the holder before it, whose session read neither: so each of the phase's `role_forwards` allows one second delivery that no transcript shows.
The listener still makes the consumer again where a pull request waits on it, its filter changed, it has delivered past the stream's end, or it is gone. It then counts as another consumer, and what comes back as first deliveries.
So the judge takes a receipt that is not its session's first of the message as either.
The other kinds may there be 10% outside of their bounds.

The same line parts the rest of the phase.
Only an event that ends a session, a listener or a server can make the system refuse load, keep a receipt from its answer, deliver a message again or leave a stop with nothing to delete.
In every other phase the refusals are those of the `request_answer` lines, each receipt is answered `done`, and its delivery count is how often its session had the message.
Each receipt and stop names the listener that its session had registered at.
The Job's record is a second source for what the run was given: the driver's environment states the results folder, the run file's SHA-256, the harness commit, the store's class and the pod's deadline, and the record must name the same.
Each control patch that the record names, of a build or of the harness, must have the SHA-256 of the committed `controls/` file.

The judge reads each event part and each output part that the record cites, and holds it to its size, SHA-256 and generation.
What the event parts hold is a second source for the record:

- each program of `programs` to its `process_start` line, but for its end and its connection names;
- each process of `processes` to the last `process_sample` line;
- each consumer of a phase's `service_consumers` to the `consumers` and `profile_service_readers` lines of its window;
- each hand-back in `role_claims` to a stop's `role_hand_backs` or a `profile_role_release` line, and each of those to a hand-back;
- each of the `absences` to what took its session away at that moment: `absent_recipients`, which stored a message for it; `revoke_credential`, by the reload that it made for it; `count_at_send`, which names it in `absent_sessions`; or `role_transfer_unread_mail`, whose act names it;
- each `load_error` line that names an event, a drive or a planted fault to the time at which that ran, from when the call was due until it ended. An action that was not made since another was refused is held to that refusal, which its `cause` names;
- each delivery of a replay, by its route and its event, to the one that the corpus and the run's `seed` put in its place;
- a phase's lag of messages and webhooks, its refusals, the messages that the stream took and the sender that each names to the `request_answer` lines;
- the subject of each direct and each role message to a `send_direct` or `send_role` line that was open when the stream stored it. Beside an event, an answer that leaves open whether the stream took the message counts for one minute more. A role's message must also be on the subject of a session that `role_claims` lets hold the role at some time from its request on, or for a forward from its kept copy on, since the listener finds the holder before it stores;
- the sender of each stored message to the one that its request names. A message that a webhook or a wake of the listener brought has none;
- each message on a kept lane that has the role and the id of an earlier one to that one, which its `CopyOf` must name and whose sender it must have. Each message of the load has an id, and so has each wake. The subject of a role's kept lane names the role.

The lag of any other action, and what `load.waited` counts, has no line of its own: the record alone holds it. So does the subject of a message that a webhook brought, since its request names none.

A drive is held to what the run stored of the same moments (`judge_drives.go`): its messages to the phase's `stored_messages` and `recipient_transcripts`, its calls to the `request_answer` lines, its claims to `recipient_changes`, and each log line that it cites to the output of the program that it names.
The audit is held to itself and to the run file (`judge_audit.go`): each step's ratio and verdicts to its two totals, `by_program`, `observers` and `unknown_clients` to `by_client`, the whole run to `audit-subjects.json`, the pending limits to the run file's, and `nojs_requests` to its schedule, its share and its advisories.
Each registration's `ConsumerStart` and `ResumeSeq` must follow from its client's first registration and from what its session received, and its topics from `recipient_changes`.
`ResumeSeq` is the last message that the client had answered with `done`, or the one before its consumer's start where that is later. An answer of the last 100 ms may not have moved the client yet. This holds beside an event too: an event moves a consumer, and never a client.
A session's first consumer starts at the end of the stream, and no later one starts before the last or past the stream's end. A refused registration starts none.
A listener that deleted the consumer of a session which had just come back makes it again, so the session is told another `ConsumerStart`.
In a run without events the judge takes such a move only where a listener's own output says so, in a line for that session and that start from between its two registrations, and where no stored message of the session lies between its old position and the new start.
A phase lists only the messages of its measured window, so for the rest of the run the `request_answer` lines show this: a send that the session may have been owed in between, and that no receipt shows, fails the run.
Only a 4xx shows that a send stored nothing: the listener also answers 503 where the stream may hold the message.
A receipt shows a send by its sequence where the answer names one, and else by its subject and the time of its storing, and one receipt shows one send.
The line of a webhook names only its route, so it may be for each session that follows a topic of that sender: a session that follows GitHub or Slack topics fails if one of that sender's webhooks falls in between and no receipt shows it.
That is meant: where the record cannot show that nothing was jumped, the run fails.
The `not-served` clause of the check says in its detail how many consumers were made again in each step.
A session's start that was refused and made again is one action with two registrations; a claim that ended before it registered is one with none.
In a phase without events a receipt shows a later delivery than its session had only where a reload in the `harness_reloads` of an event or a drive ran at some time between the message's storing and its receipt: the reload can keep a listener from what it needs to hand the message on, so that it gives the message back.
A planted fault makes no reload, so one in a fault's record would explain nothing.
The `not-served` clause also says how many receipts of each phase came so.
In a run with no event and no fault, a session follows a role's messages exactly where it claimed the role.
The stream's id must be the one in the last step's stored `/jsz` answers.

Timing checks decode only the registration, stop and frame fields they need, once per relevant phase.
They reconstruct the exact live session set from successful registrations and successful session deletes at the event boundary, including earlier phases for carried sessions.
A replica kill further selects only sessions assigned to its `instance_id`; a same-count list containing another known session does not establish coverage.

| R3 asks for | Field | Event-part lines |
| --- | --- | --- |
| the offered load | `phases[].offered` | `r3_summary` |
| the answer time of each send and publish | `phases[].answers.send_direct`, `send_role` and `publish`, each with its answers by outcome and, in `from_schedule`, the same times counted from when the schedule had each request due; `publish` holds the listener's HTTP topic publishes and the harness's native publishes; `request_answers` names the individual observations' parts | `request_answer`; aggregates in `r3_summary` |
| the time until each session is current again after a reconnect of every session | `events.reconnect_all[].current_again`, with `not_current`, and `messages_waiting`, the sessions that a message waited for; `timing_observations` names the individual observations' parts | `current_again`; aggregates in `event` and `r3_summary` |
| the time from a replica's kill to the next delivery to each of its recipients | `events.kill_delivering_replica[].next_delivery`, with `no_delivery`, `messages_waiting` and `stored_after_kill`; `timing_observations` names the individual observations' parts | `next_delivery`; aggregates in `event` and `r3_summary` |
| the time until the stream accepts again after a server's loss | `events.kill_nats_server[].stream_accepts_again_ms`, with the stream's leaders in `stream_leader_before`, `stream_leader_at_kill` and `stream_leader_after`, whether the killed server led the meta group too in `led_meta_group`, and its own return in `server_serves_again_ms` | `event` (the `kill_nats_server` record), `r3_summary` |
| the answer time of each webhook delivery | `phases[].answers.webhook` and `replay.answers` | `request_answer` for profile webhooks; `webhook_delivery` for corpus replay, never both for one delivery; aggregates in `r3_summary` and `replay.answers` |
| the time of each revoked session's last message on each path | `events.revoke_credential[].sessions[].last_message_by_path` (`direct`, `role`, `topic`), with the first message that the session missed on each path in `first_missed_by_path` | `event` (the `revoke_credential` record), `r3_summary` |
| the JetStream consumers with their names every 10 seconds | `consumer_reads` (`interval_s`, `reads`, `missed`, `max_gap_s`, the longest time between the starts of two consecutive reads of a step's schedule, which `events.consumer-reads` allows up to 10% over `interval_s` for the time a read takes to start, and `streams`, for each stream the reads that covered it) | `consumers`, one line for each read; `consumer_count`, one short line for each; `r3_summary` |
| the key-value writes a second of each bucket | `phases[].kv_writes_per_s`, by bucket, over the step's schedule alone (`started_at` to `ended_at`): the writes of its sessions' starts before the clock, and those after the schedule ends, count in neither the writes nor the time; every bucket that the run's cluster holds has a rate ("The members a run owes") | `kv_sequences`; `r3_summary` |
| the stream bytes read for each delivered message | `phases[].stream_bytes_per_delivered`: `stream_bytes_read`, what the consumers of the programs under test read, for each of `counts.delivered`, which the judge divides again; `stream_reads` holds each kind of consumer's part (below) | `r3_summary` |
| the peak and end memory and CPU of each process | `processes[]`: `peak_memory_bytes`, `end_memory_bytes`, `peak_cpu_cores`, `end_cpu_cores` and `cpu_seconds` of each program generation, each NATS server's container, the harness, Postgres as its whole process tree and Prometheus, and each NATS server's `container` (below) | `process_sample`, with the values so far at each sample; `r3_summary` |
| each planted fault | `faults.<name>`: a made fault holds every measured field; a failed, refused or not-run one holds the fields it read before it stopped and its `boundaries`, and its `error` says why | `event` (the fault's record) |

What each measure starts and ends at:

| Field | Starts | Ends |
| --- | --- | --- |
| `phases[].offered`, `counts` | a message stored at or after `ramp_end_at`, by the stream's own time; `offered` leaves out the harness's control messages, and `counts` holds them | a message stored before `ended_at`; its receipts count until `settled_at`, or until `comparison_cut_at` where the settle did not end |
| `counts.storage_to_receipt` | the stream's time of the stored message, of the profile's own traffic alone | the session's client has the message's first frame |
| `answers.send_direct`, `send_role`, `publish`, `webhook` | the request is sent; `from_schedule`: when the schedule had it due | its answer, its refusal, or its own limit |
| `reconnect_all[].registered_again` | `reconnect_at`: every session's connection is closed, and all start to connect again | the session's first registration that its new listener accepted |
| `reconnect_all[].current_again` | `reconnect_at` | the session's client has the message that was stored for it between `all_closed_at` and `reconnect_at` |
| `kill_delivering_replica[].stored_after_kill` | `killed_at` | the stream's time of the message that waits for each session |
| `kill_delivering_replica[].next_delivery` | `killed_at`: the kill was sent | the session's client has the message that was stored for it after the kill and before it registered at a survivor; the storing, `stored_after_kill`, is in the time |
| `rolling_restart[].next_delivery` | the stream's time of each of the event's messages, the first one stored after `sigterm_at` | the session's client has the message's first frame from the new process |
| `kill_nats_server[].stream_accepts_again_ms` | `killed_at`: the node supervisor's answer to the kill of the server that led the stream | the acknowledgement of the first probe that was sent after `killed_at` and accepted, whether or not the server is back |
| `own_messages.storage_to_receipt` of an event | the stream's time of each message that the event stored for a session | the session's client has the message's first frame, by the comparison cut |
| `kill_nats_server[].server_serves_again_ms` | `killed_at` | the killed server's first 200 at `/healthz` after `restarted_at`, when its process was started |
| `revoke_credential[].last_message_by_path` | none: it is a time of day | the session's client has the last frame of each path in the whole step, whichever message it carries; the event sends on each path every 100 ms from 1 second before the revocation to 5 seconds after it, so the time is no older than that where the path worked |
| `revoke_credential[].first_missed_by_path` | none: it is a time of day | the stream stored the first message of each path that the session never had, with no later one received on that path |
| `consumer_reads.max_gap_s` | the start of one read of a step's schedule | the start of the next |
| `kv_writes_per_s` | each bucket's last sequence at `started_at`, and 0 for a bucket made during the step | its last sequence at `ended_at` |
| `stream_bytes_read` | as `counts` | the consumer's position in the last consumer read, `stream_reads_through_at`, after the settle |
| `processes[]` peaks and `end` values | the first `process_sample`, before the first step; a CPU value is the mean between two samples | the last sample, after the last step or before the process is stopped |

**The members a run owes.** Which processes, streams and buckets those rows must hold comes from the run.
A missing member fails the step, and it fails the clause, which names it:

- **Processes** (`events.resources`): the first generation of each program the run file starts, every generation that `programs[]` says an event started, each of the three servers `nats-0`, `nats-1` and `nats-2`, the harness, Prometheus, and Postgres where the run file runs Dispatch.
  A sample fails while a process that the attempt started runs and nothing measures it.

- **Streams** (`events.consumer-reads`): each stream that a server's `/jsz` lists at the last step's end (`cluster.streams`).
  A stream that was there at the first sample must be in every sample that was not missed; one that a program made later counts from its first.
  A sample fails the step where the server names a stream no more that the harness made or an earlier sample read.

- **Buckets** (`events.kv-rate`): each of those streams that is a bucket's (`KV_<bucket>`), in every phase.
  The harness makes the buckets that a listener copies, and each build makes the others that it needs: at the baseline build 9c715778 a run holds seven, and at a build whose listeners keep the merge state it holds `envoy_merge_state` too, so neither run owes the other's.
  A step reads every bucket's last sequence just before its clock and just after its schedule, each in one `STREAM.LIST`, and fails where either read has no answer or lacks a bucket that the other holds or an earlier sample named.
  A bucket whose stream was made after the first read, as a drive's own Dispatch makes one, starts from no write.

`stream_reads` counts, for each kind of consumer, the messages of the phase's `counts` that NATS delivered to it, from the consumer reads the run makes every 10 seconds, so it asks NATS for nothing more.
Its `consumers` are those that a consumer read at or after `ramp_end_at` found: one that ended before then is none of them.
It counts the notification stream's consumers alone, and so does the recipient ledger: a bucket's watcher reads no notification.
A message counts once for each consumer whose filter matches it and whose delivered position passed it, at the size a server counts for the delivery, its headers and its body.
A consumer's delivery counter shows how many second deliveries it made and not of which messages, so each counts the mean size of that consumer's messages.
Those that the counter held at the consumer's first read at or after `ramp_end_at` count nowhere, so the ramp's are left out, with those of the at most 10 seconds between the ramp's end and that read.

| Kind | Consumers |
| --- | --- |
| `session` | the sessions' own consumers |
| `listener` | the durables the listeners bind |
| `service` | the durables of the other programs the run starts |
| `stand_in` | consumers the harness runs in the place of services the run does not start; `stream_bytes_read` leaves them out, and the harness's own ordered reader is in no kind |

Each phase entry has its `step` index, `started_at`, `ramp_end_at` and `ended_at`, and, in a run that selects an observer other than `core`, its `offered_labels` ("The observer driver handle").
Its `tcp_counters` hold two reads of the pod's kernel, `start` just before the schedule started and `end` just after it ended, each with every counter of the `Tcp` line of `/proc/net/snmp` (`tcp`) and of the `TcpExt` line of `/proc/net/netstat` (`tcp_ext`), by the kernel's names and with their raw values.
A full accept queue moves `ListenOverflows` and `ListenDrops`, a close with unread data `TCPAbortOnClose`, data that arrives after a close `TCPAbortOnData`, and each reset sent `OutRsts`; the counters are the whole pod's, so one that moved names no program.
Its `request_answers` has `parts`, the event-part names, and `count`, the number of observations assigned to that phase and step across preparation, ramp, steady load and settling.
Parts can also contain unscoped preparation probes; those rows keep null `phase` and `step` and do not count toward the phase.
Each request carries its own phase and step, so another step's answers cannot become this step's offered traffic.
A request is answered once its whole answer is read; one that breaks off is a `transport_error`, whatever its header said.
A request's `answer_ms` is its monotonic duration, and its `answered_at` is its `started_at` plus that duration, so a wall clock the host adjusts during a request moves neither.
The answer aggregates use only that step's completions in `[ramp_end_at, ended_at)`, including HTTP refusals, transport failures and native publish errors.
The rows outside that steady window remain available with their `window` label.
`from_schedule` counts each request the schedule had due in that window, whenever it was answered, from its `scheduled_at`: a stall that holds up the sends themselves shows there and not in the times from the send, and one at the window's end is not lost with it.
A request that no schedule made, as an event's own, has no `scheduled_at` and counts only from its send.
Corpus replay uses the same recorded delivery times for its phase aggregate and `replay.answers`; the latter includes all deliveries of that replay.

The answer time of a publish covers the harness's own native publishes as well as the listener's HTTP topic publishes.
A profile's recipient kinds are `session`, `role` and `service_durable` (`profileRecipientKinds` in `profiles.go`), none of them an HTTP topic publish, so the `publish` samples of a profile's own messages come from their native publishes.
Neither the answer times nor the answers by outcome hold a request whose bytes carry the text of a control message (`harnessdrop.ControlMarker`): an event's own sends, a recovery probe, or a drive's or a fault's requests.
Such a request keeps its row, marked `control`.
The harness's native publishes are each profile message's JetStream publish, each recovery probe until the stream accepts one again (`kill_nats_server`, and a drive's stream freeze), the stored messages of `takeover_stalled_handback` and `webhook_replay_in_process`, and the core publishes of `undecodable_role_envelope` and `unreadable_role_frame_kept`.
Each native row records one outer publish, including the SDK's own retries within the call; it holds the call's `transport`, `subject` and outcome, never its payload.
A profile message's observation starts before `workloadRaw` encodes its envelope and ends when `js.Publish` returns.
Other JetStream observations start just before the publish call; core observations start just before the publish and end when its connection's flush answers or either call fails.
A JetStream publish (`nats_jetstream`) ends in `pub_ack`, JetStream's acknowledgement that a stream stored the message, with its `stream_seq`, or in `publish_error`.
A core publish (`nats_core`) ends in `flushed`, the server's answer to its connection's flush after the publish, which shows that the server read it and acknowledges no storage, or in `publish_error`.
None of these is an HTTP status: the timing verdict refuses a row whose outcome is not its own transport's, such as an HTTP status on a native row or `pub_ack` on an HTTP row.
An HTTP row names `transport: http`.
R4's `publish_ack` ("Step reads") keeps its own population, the profile messages' publishes that JetStream acknowledged, and takes the same encoding-inclusive time as each one's `pub_ack` row.

The HTTP transport and each native publish capture completion before recording the answer, so recorder locks, spill I/O and uploads extend neither the observation nor R4's `publish_ack`.
The recorder buffers at most 256 raw observations before spilling a batch to a local file; concurrent callers can each be spilling one batch.
At step end the harness streams that file to event parts in batches of at most 256 rows, without holding the response-record mutex during file or object-storage I/O.
It removes the local file after that drain.
Only the numeric steady-window samples needed for the exact nearest-rank percentiles grow with the step's traffic; they are discarded after the aggregates are computed.
Failed and partial steps drain their collected observations too.

Each reconnect or replica-kill event's `timing_observations` has `parts` and `count`, including sessions with no observation.
A row measures to one message, which the event stored for that session while the session could receive nothing: `stream_seq` and `stored_at` name it, and the evidence `messages_waiting` holds the copy that the stream stored.
No other message counts, whether an older one that is handed over again or one that is stored later.
A `current_again` row measures from the reconnect event's `reconnect_at` until the session has that message, and `registered_at` holds its first registration that its new listener accepted.
Both lie within the settle bound, or the row holds no time.
A `next_delivery` row measures from the actual `killed_at` until the session has that message, through the step's `ended_at`.
`timing_observed_through_at` on the kill event is that step-end boundary.
The rows hold every session that the event acted on.
A session that is slow, absent or revoked reads no message at once, so none waits for it: its row holds no message and no time, and it counts in neither the aggregate nor `not_current` or `no_delivery`.
A session whose message had not come by the boundary counts in `not_current` or `no_delivery`.
Compare these times, `stream_reads.session` and `stream_bytes_per_delivered` only between builds that restart a relay in the same way.
A listener since cybermonklabs/legion#14818 keeps the session's consumer, which takes 250 ms or more where messages are unconfirmed and reads fewer messages again; an older one makes the consumer again.
An unobserved answer or frame keeps its session identity with null `observed_at` and `ms`; its known `origin_at` remains present.
If the kill itself did not occur, `origin_at` is null too.
These rows describe what each session read while assigned to a listener, not which process an opaque reply inbox identifies.
The timing verdict reads the cited parts and compares the individual observations, source transcripts, origins, boundaries and aggregates.
Summary-only, missing-recipient or inconsistent timing evidence cannot establish full timing coverage.

A value not read is `null`, never 0.
An absent load section `replay`, `evaluator` or `audit` is written as explicit `null`, never omitted.
Each child generation keeps its last successful resource sample if it ends during a `/proc` read; a process that later reuses its PID is not charged to that generation.
A read or parse error from a live child still fails the step.
`/proc/<pid>/io` requires each of its seven counters exactly once, in any order; zero values and unknown fields are allowed.
Postgres is sampled as its whole process tree, the postmaster that `postmaster.pid` names and every process under it, and `tree_processes` says so with the most processes one sample held.
Its memory is the sum of each process's proportional share (`Pss` in `/proc/<pid>/smaps`), so a page of its shared memory counts once, however many backends hold it, where a sum of their RSS would count it for each.
Its CPU is each process's own time with that of the children it has reaped, so a backend that ended keeps its time in the tree.
A backend that ends while the tree is read could count in neither place, so the tree is read again, up to ten times, until the postmaster's reaped time is the same before and after a read.
During a harness-planted NATS outage, the node keeps reading container memory without inventing a live process or CPU sample.
The resource summary keeps its last real CPU measurement until restart.
After restart, it adds each retired generation's last observed CPU ticks to the current generation's ticks.
PID and process start time identify each generation.
A decrease in the same live generation, an unexpected death, or a live process or cgroup read failure still fails the run.
Each NATS server's entry of `processes` has `container`: its container's `memory.current`, `memory.max`, `memory.events`, `io.stat` and `io.pressure`, the counts of its store's disk (`disk`) and its server's `GOMEMLIMIT`, from its node's last read-cgroup answer of a process sample, each `null` where that answer did not read it.
An OOM kill that `memory.events` counts (`oom_kill` above 0) fails the run as an unexpected death does, and the failure names the container's state.
A node that answers no read-cgroup of a process sample within the 30 seconds that each command to a node has loses its server: `container.lost_at` is set, the other values stay its last answer's, and the run fails naming them.
The kubelet's OOM kill of a whole container ends `envoy-node` with its server, so no answer can read that kill: the record then holds the last state read before it and the lost server.
If the step's sampler fails, the failure record puts the labeled sampler cause before the schedule's cancellation error.
Consumer reads wait for authorization reloads to finish because NATS temporarily removes the account's JetStream API import.
For a native node, the harness observes completion through `/varz`'s `config_load_time`, not the acknowledgement of SIGHUP.
The read-start time includes that wait.
One consumer read (a sample) is `STREAM.NAMES`, the notification stream's `STREAM.INFO`, every page of the `CONSUMER.LIST` of each stream that `STREAM.NAMES` names and a `CONSUMER.INFO` of each name a page answers in `missing`, and it lasts at most `bus.RequestTimeout`, 10 s, whatever the step's deadline: a server can drop such a request and never answer it.
A `STREAM.NAMES`, `STREAM.INFO` or `CONSUMER.INFO` with no answer after one second is sent again, once a second, until one send answers or the sample's bound ends; none starts a gather on the server.
A clustered server answers a page once it has gathered the info of each consumer the page lists, and after four seconds it answers with each consumer that did not answer in `missing` (nats-server's `jsClusteredConsumerListRequest`); a page sent again before that answer would start another gather.
So a `CONSUMER.LIST` page with no answer five seconds after its first send, a second after the server's gather, is sent once more, and never before, so two gathers of one page never overlap; a page that would be due again sooner fails the sample instead of being sent.
Every send stays open until the sample ends, and the first answer of any send of a request is the one the sample uses.
The notification stream's pages are requested together: offsets 0, 256, 512 and so on, as many pages of 256 as the `consumer_count` of that sample's `STREAM.INFO` needs, at least one.
`STREAM.NAMES` is sent beside that `STREAM.INFO`, so the notification stream's pages wait for neither the names nor another stream, and its answer has page 0 of each other stream requested at once.
Those are the buckets, whose consumers are the listeners' watchers: their number follows the listeners, not the sessions, so one page holds each.
With the eight buckets of a run at the head, a sample makes nine requests more than one of the notification stream alone, at any scale: 19 in place of 10 at one times, where 2,192 consumers fill nine pages, and about 93 in place of 84 at ten times, where about 21,000 fill 83.
Twelve watchers of 0.8 kB each and the nine answers around them add about 11 kB to a sample's 2.6 MB at one times and to its 25 MB at ten times, and nine objects to those stored after the timed read.
The server gathers each clustered page on a goroutine of its own, so the gathers of one sample overlap.
While a stream's last page is full or its `total` reaches past the pages requested, the pages after it that the total needs, at least one, are requested together too.
A page is full when its positions, the distinct names among its consumer infos, `missing` and `offline`, reach 256.
NATS 2.15.1 can omit missing consumer infos and can also include an all-peers-offline placeholder whose configuration has a name but whose top-level name is empty.
The placeholder and its `missing` name occupy one position, not two.
A standalone server can return 256 healthy infos plus offline names in the same page because its limit counts healthy infos, not all positions, so its next page repeats infos the page held.
Each name a page answers in `missing` is read with `$JS.API.CONSUMER.INFO.<stream>.<name>` as soon as its page answers, and these direct reads run together.
The sample is complete only when every page and direct read answered within the bound, each name in `missing` has its info from the server or the server's `consumer not found` (error code 10014), which records it as gone, and no page names an `offline` consumer.
An `offline` entry makes the sample incomplete and increments `missed`, even when every request answered within the bound; the other pages and direct reads are still waited for, as evidence.
A refused or undecodable first answer of a request ends the sample at once, and so does a page at an offset below its `total` that holds no position.
The read counts once in `reads`; a sample that is not complete, within the bound or at all, is one `missed` read, and keeps its error and the consumers of the pages and direct reads answered before it ended.
No request a server answered is sent again, no later answer of an answered request is used, and no earlier sample stands in for one.
`values` holds the infos of the answered pages, less each name a page lists in `missing` or `offline`, then the infos of the direct reads, each consumer once by its stream (`stream_name`) and name.
Each `consumers` line keeps `at` (the timed read's end), `values` and any `error`, and adds `started_at`, the whole sample's `duration_ms`, `source` (`api`), `requests`, `pages` and `direct_reads`.
Each request holds its `name` (`STREAM.NAMES`, `STREAM.INFO`, `CONSUMER.LIST offset <n>` or `CONSUMER.INFO <consumer>`), its `stream`, absent for `STREAM.NAMES`, `started_at` (the first send), `sends`, `answered_at` (the first answer of any send, null if none answered) and `send_records`, each send in the order they began with its `started_at`, its `answered_at`, null if no answer came before the sample ended, and `raw`, its answer.
Each answer of each send, `STREAM.NAMES`' and `STREAM.INFO`'s and a later answer of an answered request included, and a refused or malformed answer too, is stored unchanged under `reads/` after the timed read ends and releases the authorization-reload lock.
No file or object-storage call occurs inside the timed sample, and storage uses the caller's context, not the sample's ended context.
A sample's replies are stored 16 at a time: the next sample waits for the last of them, and one after another they would take longer than its interval above four times the profile.
Each `pages` entry names its request and its `stream`, and retains `total`, `offset`, `limit`, `consumer_infos` (the raw info-entry count), `missing`, `offline` and `raw`, a reference to the stored answer the sample used, with its exact size, SHA-256 and generation.
Each `direct_reads` entry names its request, its `stream` and its consumer (`name`), and retains `gone` and `raw`, as a page does.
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
The sample is complete once every server read answered, the answers hold every stream of the run, and they together name as many consumers of each stream as any answer's `consumer_count`.
A server counts a stream's consumers before it lists them, so a consumer that ends in between is counted and not named: the sample then reads each server again, 250 ms later, within the same 10 s, and is the last of those reads.
A server that does not answer, a consumer no answer names in any of them, and a sample past 10 s each make the sample one `missed` read, as an API sample's failure does.
`values` holds each consumer the answered pages name, once, by its stream and name, as the first server read that names it answered it, with `num_pending`, `num_waiting` and `cluster.leader` null: a follower's values of those are not the leader's.
The sampler stays on the API outside that window, since only the leaders' answers hold those three values.
The window ends at the first complete sample whose answers name, for every consumer of every stream, the same leader on a live server; the next sample reads the API again.
A bucket's watcher has one copy, on one server, so no survivor's answer names a watcher that the killed server held, and the API answers for it only with an error (`consumer is offline`) until its listener makes another in its place or that server is back.
So the window records in `sole_copies` each consumer whose only copy was on the killed server at the last API sample before the kill, and with any there it ends only once that server serves again: its first 200 at `/healthz` after its restart, which `kill_nats_server` waits for (`WaitServer`).
A live server is one the kill left running, or the killed server once the harness's restart of it has completed (`kill_nats_server` after its `down_for`) and the server has answered a read of its own since then: during an election a follower's `cluster.leader` can still name the killed server, so a name alone ends nothing.
No read the harness already makes is that server's own and timed between its restart and the next sample, so each `/jsz` sample after the restart reads `/varz` of the restarted server alone, beside the `/jsz` reads, until one answer comes from it (its `server_name`) by the sample's cut, the time its last `/jsz` read answered; that read's failure fails nothing, and the restarted server's `/jsz` is never read.
An answer that comes after the cut is kept in `restart_reads` with its own times and counts in no sample, so the next sample reads that `/varz` again.
A `/jsz` sample's line has `source` `jsz`, no `requests`, `pages` or `direct_reads`, and `jsz_rounds`, how many times it read its servers, `jsz_reads` and `kill_window`, and `restart_reads` where it read a restarted server.
`jsz_reads` holds each read of the sample, in order: an entry names its `server` and holds each page the read began, with `started_at`, `completed_at`, `object` and `error` as a step read holds them and its reply stored unchanged after the timed read, and the read's `error`, null where it answered.
`kill_window` holds `killed`, the servers the window's kills took down, `started_at`, when the harness asked for the kill, `ended_at`, when the last answer of the sample that ended the window came, null in the samples before it, and `restarted` once a restart completed: each restarted server with `restarted_at`, when the harness's restart of it completed, `answered_at`, when its `/varz` first answered since then, and `serves_at`, when its `/healthz` first answered 200 since then, each null until it has.
Each `restart_reads` entry names its `server` and holds its `read`, timed as a step read with its answer stored unchanged after the timed read.
A run with no planted kill reads the API in every sample.

The focused paging cases run from `packages/envoy`:

```sh
go test -count=1 -parallel=1 -timeout=3m \
  -run '^(TestConsumerPaging.*|TestASampleReadsTheConsumersOfEveryStream|TestASampleMissesWhereAnotherStreamsPageDoesNotAnswer|TestAStreamTheServerNamesNoMoreFailsTheStep|TestIncompleteLoadRunPreservesNATSServerLogs|TestAKillWindow.*|TestTheSampleInFlightAtAKill.*|TestAJszSample.*|TestASurvivorServesOneSamplerJszReadAtATime|TestALeaderOnTheKilledServerIsLiveOnceItsRestartCompletedAndItAnswered|TestAnInfoRequestWithNoAnswerIsSentAgainEachSecond|TestAPageWithNoAnswerIsSentOnceMoreAfterTheGather|TestASampleFailsWhereAnInfoRequestStaysUnansweredOrAPageIsSentAgainInItsGather)$' ./loadtest/envoyload
```

`TestConsumerPagingAtScaleOne2169` retains the scale-1 population of 2169 and the ten-second whole-sample bound.
Its cases separate a healthy complete traversal, and a first page with eight missing names, one of them offline, which must fail as incomplete once each missing name was read directly.
Two cases must complete with every page answering after four seconds: the captured page 0 of a three-server run (`testdata/captured/reads/`), whose two `missing` names are then read directly, and nine pages that each answer one name in `missing`, one of which the server answers `consumer not found`.
Three controls must each fail the sample: a direct read that stays unanswered, an `offline` name, and a page answered after the bound.
In each case every page is sent at the sample's start and each direct read when its page answers, each once where it answers in time; the unanswered direct read is sent again each second, and the late page once more five seconds after its first send.
These cases test the reader against a scripted server; only a run on a three-server cluster shows a live sample's pages overlapping.

`TestASampleReadsTheConsumersOfEveryStream` reads three streams, one of them a bucket of 257 consumers and one with none, checks each stored answer against the script's bytes, and checks that neither the stream bytes nor the recipient ledger counts a bucket's consumer.
Its two controls are a bucket's page that never answers, which makes the sample a miss at the ten-second bound, and a stream the server names no more, which ends the step.

`TestAnInfoRequestWithNoAnswerIsSentAgainEachSecond` answers a `STREAM.INFO`, and in another case a `CONSUMER.INFO`, only on its third send, a second after the second, and checks every send's start, answer time and stored answer, including an earlier send's answer that came after a later send's, which the sample does not use.
`TestAPageWithNoAnswerIsSentOnceMoreAfterTheGather` leaves a page's first send unanswered; its second send, five seconds in, answers four seconds later and completes the sample.
Two controls must each fail the sample (`TestASampleFailsWhereAnInfoRequestStaysUnansweredOrAPageIsSentAgainInItsGather`): a direct read no send answers, sent each second to the bound, and a page due again two seconds into its gather.

The kill window cases kill `nats-2` of a three-server cluster through the workload's own node exchange and serve the other two servers' `/jsz` from a script.
`TestAKillWindowRunsFromTheKillToTheFirstAnswersThatNameALiveLeaderForEveryConsumer` reads the API before the kill and after the window, and `/jsz` from the kill until the first answers that name one live leader for every consumer, with the window's start and end in the record; a consumer with no leader, one led by the killed server and one the survivors name different leaders for each keep the window open.
`TestTheSampleInFlightAtAKillReadsTheSurvivorsJszWithinItsOwnBound` kills three seconds into a sample whose page never answers: it completes at seven seconds with no API row, or misses at ten where the survivors answer eight seconds after the kill.
`TestAJszSampleRecordsTheLeadersOwnFieldsAsNullAndEveryOtherFieldAsAnswered` checks the null fields, every other field as answered, the stored pages and their times, and the schema.
`TestAKillWindowCoversTheConsumersOfEveryStream` gives each server a bucket's watcher of its own: the window's samples name the survivors' two, record the killed server's in `sole_copies`, and end the window once that server serves again.
Three controls must each fail the sample: a survivor that does not answer and a consumer no answer names (`TestAKillWindowSampleFailsWhereASurvivorDoesNotAnswerOrNoAnswerNamesAConsumer`), and a second read started beside an unanswered one (`TestASurvivorServesOneSamplerJszReadAtATime`, which also reads a server again once it answered).
`TestALeaderOnTheKilledServerIsLiveOnceItsRestartCompletedAndItAnswered` restarts `nats-2` through the node exchange: a leader the survivors name on it keeps the window open while the restart is under way and after it completed while its `/varz` has not answered, and the first sample in which that `/varz` answers ends the window.
Its other rows hold the cut: an answer at the cut ends the window, while an answer that comes after the cut and before the sample collects its read, or one that names another server, keeps it open.
`TestAKillWindowEndsAtTheFirstSampleWhoseLeadersAreAllOnLiveServers` keeps the window open at a consumer with no leader after the restarted server answered, and ends it at the next sample, whose leaders are all on the survivors or the restarted server, without reading that server again.
These cases use no real server kill; the proof is an `h-v-events` run on a Job.

### Event parts

Each line of `events-<n>.jsonl` is one JSON object with `at` and `kind`.
The load workload also writes `value`, the record of that kind; its timing kinds require the typed value in `$defs.event_part_line`.
`at` is the time the harness wrote the line, except for `request_answer` (`answered_at`), `load_error` (`ended_at`), `current_again` and `next_delivery` (`observed_through_at`), and `webhook_delivery` (the time just before the delivery's request).
`event_parts` in the record lists each part with its size, SHA-256 and generation.
A part that has begun its serialized write has a separate 30-second publication bound, so an action's deadline cannot leave a stored part behind an unadvanced index.
An already-ended caller starts no new part.
The action's observation keeps its original deadline; publication of an in-time result is not another observation.
The consumer sampler publishes its completed read record even when its caller canceled the read, retaining the original error and timestamps.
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
| `process_sample` | before the first step, at each sample of a step's sampler, before each `SIGKILL` and `SIGTERM` the harness sends a replica and each `SIGKILL` the probe's control sends, after the last step, and once more at the run's end | each process's `R3Process`, as `processes[]` holds them, with its peak and end values so far |
| `consumer_count` | at the run's end, one for each `consumers` line | `at`, `missed`, `gap_s`, the time since the start of the read before it on its step's schedule, and `consumers`, how many it named of each stream |
| `fetch_times` | at the run's end, one for each step | `phase`, `step` and `took_ns`, how long each fetch of the step's steady window took, from which `steps[].fetch` comes |
| `process_samples` | at the run's end, one for each process | `name` and `samples`, each with `at`, `memory_bytes` and `cpu_ns`, the CPU time so far, null while a stopped NATS server has no process: its peak and end values in `processes[]` come from these |
| `kv_sequences` | at the run's end, one for each step | `phase`, `step`, `elapsed_ns`, the length of the step's schedule, and `buckets`, the last sequence of each bucket's stream before and after it |
| `consumers` | at each sample of a step's sampler, and once more at each step's end | `at`, healthy `values`, `error` for a missed read, `started_at`, whole-sample `duration_ms`, `source`, per-request `requests`, each accepted page's metadata and raw-object reference in `pages`, and each accepted direct read's in `direct_reads`; in a kill window's `/jsz` sample, each server's read in `jsz_reads`, each read of a restarted server in `restart_reads` and the window in `kill_window` (`$defs.consumer_sample`) |
| `request_answer` | at step end, in bounded batches, including failed and out-of-window requests and native publishes | `request_id`, `scheduled_at` (absent for a request no schedule made), `started_at`, `answered_at`, `request_kind` (`send_direct`, `send_role`, `publish` or `webhook`), `status`, `answer_ms`, `phase`, `step`, `window` (`outside_phase`, `preparation`, `ramp`, `steady` or `settle`), nullable target identifiers `session_id`, `topic`, `route` and `delivery_id`, and `transport` (`http`, `nats_jetstream` or `nats_core`), `source_session`, the session that the request's message names as its sender (absent where it names none), and `control` where the request carried a control message of the harness (absent elsewhere). An HTTP row's `status` is an HTTP status as a string, or `transport_error`, whose row has the `connection` of a `load_error` where the call got one. A native publish is `publish` with its `subject`, null targets and `status` `pub_ack` (JetStream, with `stream_seq`), `flushed` (core) or `publish_error`; no bodies, payloads or authorization headers |
| `current_again`, `next_delivery` | at step end, one row for every session the reconnect or kill acted on, including unobserved sessions | `session_id`, `listener_instance` (the harness's assignment), `event_started_at`, `phase`, `step`, `origin_at`, `registered_at` (`null` for `next_delivery`), `observed_at`, `observed_through_at`, `ms`, and the `stream_seq` and `stored_at` of the message that waited for the session; the last two are null for a session that reads no message at once, for which none waits |
| `webhook_delivery` | after a corpus replay, one line for each delivery it sent | `index`, `route`, `event`, `delivery_id`, `status` (`null` for a delivery with no whole HTTP answer), `answer_ms`, `outcome` (`accepted`, `refused` or `transport_error`, an answer that broke off after its header among them), `error` (a transport error's alone), `foreign_secret`, `request_id`, `phase`, `step`, `window`, `scheduled_at` (when the replay's schedule had the delivery due), `started_at` (just before the request, after the signing), `answered_at` and `request_kind` (`webhook`) |
| `profile_state_bootstrap` | after Dispatch admits the run's initial whole state, before the first causal phase's measurement | the source URL, state/run identities, admitted sequence and slot, owed-read state, and persisted read id and timestamps |
| `profile_state_admission` | once the phase's terminal synthetic state is admitted inside measurement | the same admission witness, `measured_until` and the remaining `margin_ms` |
| `profile_kept_completion` | after the kept role's forward, cursor and done receipt complete by the hard cutoff `at + 3.5 s` (2.51 s after `exchangeAt`), inside the same measured minute because stored messages are counted by minute | role, holder, event identity, kept/forward/cursor sequences, cursor state, actual receipt, scheduled exchange time (`exchange_at`), observation time and deadline |
| `profile_service_readers` | at causal reader preparation, drain and close | `action` and each reader's role/replica, real-or-synthetic identity (`real`), `stand_in_for` (omitted except for a synthetic consumer standing in for an absent post-baseline real durable — `listener-ci-repairs` or `dispatch-ci-notifications` — on an owning `before_counters: true` build, where it names that absent durable), consumer name, creation/filter/read evidence, raw consumer info and retirement time |
| `profile_webhook_attempt` | after each causal Slack original or retry, including failure | serial and original linkage, retry number, event id, subject, original body digest/size, scheduled/send/answer times, HTTP status, original answer/store, actual duplicate window and its read time, phase/step and any error |
| `profile_role_release` | after each causal role release, including failure, outside the frozen phase comparison | action, phase/step, role and holder, listener and client-instance identities, request and response, removal/refusal outcomes, before/after role-state reads (`holder_epoch` is `null` when unserved on a `before_counters: true` listener, and no epoch is sent on its unsubscribe request), vacancy confirmation, completion and any error |
| `load_error` | at step end, one line for each call of a load action that failed while the step went on ("The load and the events") | `event` (`null` where none explains it), `hand_over`, `action`, `session_id` (of a registration, churn, kept-role claim or keep-alive), `program`, `listener` (`null` for another program), `status`, `error`, `connection` (of the HTTP call that failed; absent where it got none), `cause` (the refused action this one depended on, with its `action`, `started_at` and `ended_at`; `null` for an action that was made), `scheduled_at`, `started_at` and `ended_at` |
| `event` | at each step's end, including failure, one line for each of its events, faults and drives, and after the run-end stop | the `EventRecord` that `events.<name>[]`, `faults.<name>[]` or `drives.<name>[]` holds; the value carries no name |
| `step` | at each step's end | the step's `StepRecord`, as `steps[]` holds it ("Step reads") |
| `r3_summary` | when the workload ends | the `R3Summary` that `SummarizeR3` reads from the record ("R3: counts, times and reads") |
| `driver_hooks` | at each normal workload moment with a hook, once its hooks returned or one failed; shutdown uses the artifact described above | `moment`, `phase` (null at every moment but `phase_start`), `started_at`, `ended_at`, and `hooks`, each hook's `observer`, `started_at`, `ended_at` and `error`, null where it passed |

Registration answers and frames have no kind of their own: each phase's `registration_transcripts` and `recipient_transcripts` in `results.json` hold them whole, and an `event` line can hold, in its `evidence`, copies scoped to the sessions its event acts on ("The event catalogue").
A frame record's `ListenerInstance` is the listener the session was assigned to when the frame came, not one read from its `ReplySubject`.
Side A's own observer, `core`, writes no line.
The recorder accepts any line with `at` and `kind` (`AttemptRecorder.WriteEventPart` in `results.go`), and another side's observer, registered with `RegisterObserverImpl`, receives that recorder in `Prepare`, so a run with such an observer can hold kinds this table does not list.

### Step reads (R4)

At the end of each step the driver reads from each NATS server: the heap profile on `prof_port` in its default form and as `/debug/pprof/heap?debug=1`, `/varz`, `/jsz?accounts=true&streams=true&consumers=true&config=true` with each of its pages, `/raftz`, `/raftz?acc=<account>` of each account `/jsz` lists, and the container's `memory.current`, `memory.stat`, `io.stat` and `io.pressure`, and the counts of its store's disk from `/proc/diskstats`.
In a planted kill's window the consumer sampler reads the same `/jsz` pages of each server the kill left running ("R3: counts, times and reads"), apart from these reads and outside their window.
It also reads `/subsz?subs=1&test=$JS.EVENT.ADVISORY.API` of each account (`advisory_subscribers`), which must list no subscriber in the run with no audit.
`/raftz` with no account lists the system account's groups alone, so `raftz_accounts` holds each account's own count (`groups`) beside the replicated streams and consumers that `/jsz` named (`replicated`).
`memory.raft-groups` fails a server that lists no group of the account `ENVOY`, or whose two counts differ by more than 1% and by more than 5: the two reads are moments apart, and consumers come and go between them.

- **One five-second window.**
  The driver collects the reads at once.
  Each read keeps its start and completion times, and `collection` spans the earliest start to the latest completion on any server.
  A span over 5 seconds, a missing read or a missing page is one of the step's `failures` (`within_5s: false`), which names the server, the read and how long it took; a span over 5 seconds names each read that ended late and that server's slowest one.
  The replies are stored once the last read has ended, so the store takes none of the 5 seconds.
- **The MemStats section.**
  The `debug=1` form ends with a `# runtime.MemStats` section.
  `memstats` holds each value of it by its `runtime.MemStats` name in snake case; `Stack`, `MSpan` and `MCache` print two numbers each, which become `stack_inuse` and `stack_sys`, `mspan_inuse` and `mspan_sys`, and `mcache_inuse` and `mcache_sys`.
  `memstats_sum_holds` says whether `sys` equals `heap_sys` plus `stack_sys`, `mspan_sys`, `mcache_sys`, `buck_hash_sys`, `gc_sys` and `other_sys`, as Go's `runtime.MemStats` states.
  A section that is missing (`memstats: null`) or does not sum is a failure of the step.
  `memory.memstats` opens each stored `debug=1` file and fails where its section is missing, does not sum or is not the `memstats` of the record.

- **The disk.**
  `diskstats_values` counts what the disk of the server's store has completed since it was attached, from the kernel's `/proc/diskstats`, so its rate over a step is the difference of two readings.
  It counts writes after the kernel merged neighbouring ones, which is what a disk's rating limits.
  `io_stat_values` counts the container's own requests on each device before that merge, so it can pass the disk's rating, and it leaves out the file system's journal and metadata, so its bytes are a fraction of the disk's.
  The process samples hold both every sample interval (`processes[].container`), which gives the rates while the step's load ran.
  `io_pressure_values` holds the share of time in which some or all of the container's tasks waited for a disk.
  No clause judges these values; a missing read is a failure of the step as any other is.
- **Latency.**
  Each step records the publish-acknowledgement and fetch latency (`publish_ack`, `fetch`), of the publishes and pull requests that ended in its steady window, the window of the phase's `answers`.
  `fetch` holds one time for each pull request, a drain's too, from its publish to its last message or its status; a drain's other reads and waits are in none.
  `publish_ack` holds each profile message's publish that JetStream acknowledged, from before envelope encoding to the successful publish's return, excluding recording and spill I/O.
  Its `pub_ack` row holds that same time; failed publishes and the harness's other publishes have only their `request_answer` rows.
- **The audit run's reads.**
  A step whose servers list such a subscriber carries `including_audit_advisories: true`, as each of the audit run's must, so its reads stay apart from those of the run with no subscriber.

The stepped schedule offers six load levels, 1, 2, 4, 6, 8 and 10 times, on disks faster than production's ("Where a run runs").
Only a step whose recorded load meets the load-point rule counts as a load point.

### The API audit record (R10)

The audit run is the stepped run of `h-v-memory` again, with the same profile version, seed, builds, programs and reads, plus the audit connections.
`api_audit.go` holds the tally:

- **The connections** (`audit.connections`): one to each server, as `harness-audit`, to that server's own URL, with peer discovery off and no reconnect.
  Each records the server's id at connect and makes one subscription, `>` in `AUDIT`; a disconnect, a second subscription, a dropped message or a slow-consumer event fails the tally of each step it touches, and no dropped advisory is counted.
  A drop or a slow-consumer event reported while a boundary's `/varz` reads run fails the steps on both sides of that boundary.
  `unparsed` counts the messages it took that do not read; the tally leaves them out, so one fails `audit.no-drop`.
- **Readiness** (`audit.readiness`): before the first `/varz` read, `/subsz?subs=1&test=$JS.EVENT.ADVISORY.API&acc=<account>` of each server and account lists that server's audit connection.
  Each entry keeps the last answer's object and whether it lists the connection (`listed`).
- **The quiet point** (`audit.quiet_point`): each server's first `/varz` read, with `api.inflight` absent or 0.
  The harness makes the notification stream and the buckets before it and waits for each answer, so a server's `api.total` at this read counts the calls it answered and can be above 0.
  The harness's own consumer of the stream (`audit.stream_consumer_started_at`) and every program start after it.
- **The steps** (`audit.steps`): each server's two `/varz` reads by `now` and `jetstream.stats.api.total`; the advisories of accounts with JetStream that its connection received, that name that server and whose `timestamp` lies between its two reads; the tally by API operation (the subject with each name cut to `*`, by the committed table of `api_subjects.go`), by client name, by program, by server and by account; the advisories with no client (`no_client`); the advisories of accounts without JetStream, apart (`no_jetstream_accounts`); any `$JS.API.CONSUMER.MSG.NEXT.` pull (`next_pulls`), which fails the tally; and any client name that no program of the map uses, or that the program of its NATS user does not use (`unknown_clients`), which fails it too.
  A step passes when it holds at least 2,000 such advisories and their total is within 5% of the sum of the changes of `api.total`.
  The advisories of a connection the program map files as an observer's, the observer connection's ("The observer driver handle"), stand apart by client name in `observers`: `by_client` and every total count them, as the servers count them, and no measured program made them.
  Each advisory is filed under the client name it carries, its build included.
  `by_program` holds the calls of each program generation's NATS user, by `instance_id` and then by client name.
  A name is one its program uses when `programClientNames` in `workload.go` lists it for that generation, its build left out; every other name of that user is in `unknown_clients`.
  `audit.programs` also fails where a name in `by_program` is not in that generation's `connection_names` of the program map, or where steps that tally advisories tally no call of a listener or Dispatch generation.
- **The drain** (`audit.drain`): after every program stops, `api.inflight` absent or 0 and `api.total` equal at two reads 10 seconds apart; then the system account's `$SYS.REQ.SERVER.<id>.VARZ` answer, which is the server's last read; then a marker on `$JS.EVENT.ADVISORY.API` through that server's audit connection, whose arrival alone closes that server's tally (a receive-path hold control also records `held_advisories`, how many advisories stayed held back until after the system-account answer).
- **The whole run** (`audit.whole_run`): the two totals agree within 1%.
- **The holds** (`audit.holds`): for each server whose receive path held advisories before the tally took them, how many it handed over (`advisories`), how many of them it held (`held`), and the shortest and longest time from an advisory's receipt to its hand-over (`shortest_s`, `longest_s`).
  Only a hold control holds any, so another run's list is empty.
  `audit.hold-each` (variant `hold_each_advisory`) passes where one server's receive path held each of its advisories for at least 3 seconds.
  `audit.hold-last` (variant `hold_last_advisories`) passes where one server's `held_advisories` are at least 3% of the run's and its marker, queued behind them, was taken at least 30 seconds after its system-account answer.
- **The failures**: `audit.failures` holds every reason the run's tally fails, each with its `kind` and `detail`: each connection's, the drain's, the marker's and the whole run's; each step holds its own (`audit.steps[].failures`).
  Each kind fails the clause it concerns (`auditFailureClauses` in `judge.go`).
  A record that lacks either list fails each of those clauses.
- **Whole subjects** (`audit.subjects`): the tally by whole subject, in `audit-subjects.json` beside `results.json`.

### Other parts of the record

- `evaluator`: the Prometheus version, the rules' paths, the intervals (the probe scraped each 10 seconds, the listener and Dispatch each 60 seconds, the rules evaluated each 30 seconds, the alerts read each 5 seconds), each override, each `/metrics` answer read at the start (its status, SHA-256 and size, its body stored as `metrics/<instance id>-0.prom`), and each rule's status (`served`; `not_served`, with the series a build lacks; or `not_run`, with the program it needs, which the run file does not start) and each change of its state in Prometheus's `/api/v1/rules`, with the time the harness first read it (`read_at`) and the rule's evaluation (`at`).
  Prometheus reports a rule `unknown` until its first evaluation, with the zero time as its `lastEvaluation`: the record keeps that state with its `read_at` and `at` null, which is no evaluation of the rule and no state of its alert; `inactive`, `pending` and `firing` each come from an evaluation.
  A read fails on a rule state that is none of these four, and on `inactive`, `pending` or `firing` with no `lastEvaluation`; `/api/v1/alerts` holds only `pending` and `firing` instances, and a read fails on any other.
- `replay`: the corpus's name, source, manifest object, SHA-256 and generation, whether each staged file matched its manifest, the stated rate, the offered rate (the sends after the first over the time from the first send to the last, `null` for fewer than two), the deliveries sent, their answers by status (`transport_error` for a delivery with no whole HTTP answer) and their answer times, and the `foreign_secret` deliveries sent and refused.
- `finalizers`: each observer's finalizer, with its verdict and its record.
- `setup`: each setup hook that ran, in the order it ran ("Setup hooks"); a run with no setup hook has none.
- `comparison`: an object that a finalizer of the run may set. `results-v1.schema.json` requires only its `schema` version, and a record with none is valid.
  At most one finalizer of a run sets it (`FinalizerResult.Comparison`): a second, which the failure names with the first, or one that is no JSON object whose `schema` is a whole number of 1 or more, fails the finalization; the record keeps the comparison of the first finalizer that set one, where it is such an object.

## The harness's own tests

`test_groups.bzl` splits the package's tests into Bazel targets, so `bazel test //packages/envoy/loadtest/envoyload/...` gives each heavy test a process of its own.
Many of them start real programs and NATS servers and hold them to real times, so a machine with other heavy work can fail one though nothing is wrong.
These six have failed so:

- `TestTheRecordHoldsEachRoleSendWithItsPathCallerAndGeneration`

- `TestTheEventsShowTheirEffectsOnRealListeners`

- `TestAnAuthorizationReloadWaitsForNATSCompletionBeforeSampling`

- `TestASessionsOwnRegistrationNeverDoublesTheScheduledOnes`

- `TestAHeldMentionThatDispatchCannotSendIsNotMade`

- `TestTheHeldMentionIsMadeByTheProgramsTheRunGivesTheDrive`

Run a red one of these again alone, by its Bazel target.
One that fails alone shows a fault.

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

`loadgen envoy-corpus` builds the fixture corpus from the committed bodies of `scripts/fixtures/github/` and the Slack bodies of `internal/webhook/testdata/slack-*.json`, byte for byte.
GitHub's handler refuses a delivery without `X-GitHub-Delivery` and `X-GitHub-Event`, so `envoy-corpus` writes those two headers of each GitHub delivery: `X-GitHub-Event`, its event from the committed map of fixture file to event in `corpus_events.go`, and `X-GitHub-Delivery`, `fixture-<the fixture's file name without .json>`.
The fixture corpus's name is `fixtures-<sha256>`, where `<sha256>` is the hex SHA-256 of `manifest.json` as `envoy-corpus` writes it with `name` set to the empty string; a fixture that another change adds makes a new name, never a drift under the old one.
The fixture corpus holds only this public repository's committed test bodies, so it holds no delivery that another build may not read.

Any build may read a staged corpus, so `envoy-stage corpus` takes only a corpus whose every body this repository commits: it compares the SHA-256 of the directory's `manifest.json` with those of `committedCorpora` (`corpus.go`), the fixture corpus and `testdata/generator-corpus/`, and refuses any other before it uploads anything.
A fixture corpus built with another `-name` has another manifest, so staging refuses it.
A change of a fixture changes the fixture corpus's name and manifest, and a test then names the values to write in `committedCorpora` and in `runs/h-v-replay.yaml`.
`envoy-stage corpus` copies a corpus directory to `gs://<bucket>/in/<folder>/envoy-harness/corpus/<name>/` and prints each object's generation and SHA-256; it takes the render's `-bucket` and `-results-folder` and the directory as `-dir`.
Before it replays, the driver reads every staged file back and refuses a file whose SHA-256 differs from the manifest, since any build account may replace an object under `in/`.
It refuses an object larger than the manifest gives it, or than 25 MiB where the manifest gives no size, before it reads a byte of it, and a `manifest.json` larger than 16 MiB.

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
The judge's `replay.public-input` passes only a corpus whose `manifest.json` this repository commits, by its SHA-256 (`committedCorpora` in `corpus.go`).

`envoy-stage corpus` stages `testdata/generator-corpus/` as it stages the fixture corpus, and no other corpus of the generator until this repository commits its bodies and names it in `committedCorpora`: it verifies the directory with the same reader, then copies `manifest.json` and every file of `files` byte for byte, the manifest last, under `-name`, the corpus's name.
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
