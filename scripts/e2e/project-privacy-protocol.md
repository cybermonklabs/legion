# Project privacy prepared-scene protocol, version 1

This document and [`lib/project-privacy/scene-protocol.json`](lib/project-privacy/scene-protocol.json) define the interface between the sessions CI consumer and Legion's actual-watch driver.
This publication supplies definitions only: it adds no driver, executable, placeholder command, captured producer output or paired runtime result.
The driver implementation adds its real entrypoint and `--help` together.
The consumer implements the wrapper and standalone leaf against this contract.
The required runtime proof remains `c-return-destination-integration` in the consumer's labelled shard 1 integration CI job.
A schema check cannot establish that result.

The schema uses JSON Schema draft 2020-12.
Its `$defs` name the private files, wire messages, journal lines and final manifest below.
Select the appropriate `$defs` type when validating a producer DTO; the schema root validates the authored-example wrapper, not an on-wire envelope.
All listed fields are required unless explicitly marked optional, and unknown object keys are refused.
`stand_ins` is a typed map whose extra keys are explicitly configured non-watch stopper names, not an untyped extension bag.
Cross-record equality, provenance, timing and causal conditions below are mandatory in addition to schema validation.

## Owners and isolation

| Resource or action | Setup, operation and teardown owner |
| --- | --- |
| CI wrapper, standalone leaf and run-private directory/socket | Sessions consumer |
| kind, kube context, issuer/key access, all ServiceAccounts and TokenRequest authority | Consumer, including driver-side broker-access and stand-in subjects |
| Image build/import, controller/CRD, namespaces, RBAC and admission | Consumer |
| Session stores, pooler, actual store fence, watches, claims, writers and preservation Jobs | Consumer |
| Prepared Git origins A and B and their recording receivers | Consumer |
| Switch-harness Dispatch, separate `cmd/cipherd`, their application stores and NATS | Legion driver |
| Recording GitHub API and installation-token mint stand-in used by the broker | Driver; **this peer serves no Git origin** |
| Transparent TLS/request holds, statement-specific SQL faults | Driver |
| Real project/membership mutations, finite non-watch stand-ins and final assertions | Driver |

Each resource has one owner.
`backends.json.git_origins` echoes the consumer-prepared origin identifiers from `scene.json`; it never describes a second origin set.
All Git traffic goes to those prepared origins.
The driver must not replace the consumer's store, fence, controller, watch, Job, Git receiver or save operation with a fake.
The leaf never chooses privacy state, membership, a save destination or a case result.

The consumer creates the kind ServiceAccounts for both watches, the store fence, both real Jobs, alternate-enrollment controls, `broker_access` and every declared stand-in.
An identity supplies exactly one run-owned `token_request_kubeconfig` or private `token_file` reference.
Workload tokens come only from the actual kind apiserver, including driver-side tokens.
A private token file must contain a kind-issued token for the declared subject and audience; a fixture signer cannot replace it.
A stand-in daemon obtains the real project's broker session before making daemon-only confirmations; a projected token alone is not that session.
No signing key is part of this interface.

Keep credentials, private DSNs, seed contents and kubeconfig contents outside evidence and every checkout.
Private directories are mode 0700, credential-bearing files are mode 0600 and the socket admits only the run's user.
The driver runs without ambient production, GitHub or CI identity credentials.
The image preparation phase may use the CI lane's existing registry-read identity, but does not pass it to the Legion clone/build/driver.
Scan sanitized evidence for generated secrets before upload; a hit fails the run.

## Entrypoints and inputs

These are the committed source locations each implementation must provide, not a claim that they exist in this interface-only publication.

| Side | Entrypoint and supported arguments |
| --- | --- |
| Consumer wrapper | Integration-tagged `TestProjectPrivacyPairedReturn` in `sessions/privacy_return_integration_test.go`; selected in the existing `.github/workflows/unit-tests.yaml` shard 1 integration layer with integration decision true and the PR label `group-only-on-pr` |
| Consumer leaf | Build `sessions/internal/privacyproof/cmd/scene`; invoke `"$SCENE_BINARY" serve --private-dir "$PRIVACY_E2E_SCENE_DIR"` |
| Legion root driver | `bash scripts/e2e/project-privacy.sh`, dispatching the actual-watch check to `scripts/e2e/lib/project-privacy/return.sh` |
| Later capture helper | `PRIVACY_SCENE_CAPTURE_DIR="$RUN/private/scene-capture" bash scripts/e2e/lib/project-privacy/capture-return-scene.sh --scene-dir "$PRIVACY_E2E_SCENE_DIR"` |

The leaf's only subcommand is `serve`, with the required `--private-dir` absolute path and `--help`.
The wrapper starts it once, keeps its exact process alive while the driver runs and waits for it to exit after final storage.
The leaf must not run the driver, clone Legion or invoke the tagged consumer, directly or recursively.
Register the root shell script as `elsewhere` in `.github/e2e-scripts.json` in the commit that first implements it, not in this publication.

The actual-watch driver's complete argument set is:

| Argument | Type and meaning |
| --- | --- |
| `--check` | Exactly `c-return-destination-integration` for this adapter |
| `--head` | Full lower-case 40-hex pushed Legion head; equals the clean clone's HEAD and the supplied `legion_head` |
| `--base` | Full lower-case 40-hex actual PR comparison base supplied with that head; equals `legion_base`; its object must exist, but it need not be an ancestor |
| `--evidence-dir` | Absolute run-owned evidence directory outside every checkout and the private scene directory |
| `--private-watch-image` | The positive image's named `image_ref`, `config_digest` or `manifest_digest`, exactly matching one of `scene.json.image`'s three immutable identifiers |
| `--private-watch-revision` | Full lower-case 40-hex actual positive image source revision; equals `scene.json.image.source_revision` |
| `--required-cases` | One space-separated argument containing all eleven full identities in the case map, once each |
| `--help` | Real help supplied with the implementing entrypoint; not fabricated by this publication |

Unknown arguments, duplicate arguments, unknown checks, missing inputs and narrowed/empty/duplicate case sets fail setup.
The five common flags remain available to the other privacy checks; this document does not redefine their check registries.
There is no scene endpoint flag, endpoint environment variable, computed comparison base or ancestry gate.
The sole internal connection input is `PRIVACY_E2E_SCENE_DIR`, an absolute private directory outside all checkouts and evidence.
The first socket address is exactly `$PRIVACY_E2E_SCENE_DIR/control.sock`.
`scene.json.control_socket` must equal it.

The consumer-owned data-only pin `sessions/testdata/project-privacy-head.json` has exactly the `HeadPin` fields:

```json
{"legion_head":"5555555555555555555555555555555555555555","legion_base":"6666666666666666666666666666666666666666"}
```

Both values are full commits, not shell or executable content.
The role supplying a new head supplies its actual comparison base with it.
The wrapper preserves the pin's input bytes/hash, clones public Legion unauthenticated at exactly that head and verifies the head and available base object.
It does not derive a different base.
It exports `PRIVACY_E2E_HEAD`, `PRIVACY_E2E_BASE`, `PRIVACY_E2E_EVIDENCE_DIR`, `PRIVACY_E2E_PRIVATE_WATCH_IMAGE`, `PRIVACY_E2E_PRIVATE_WATCH_REVISION` and the internal `PRIVACY_E2E_SCENE_DIR`.
The image/revision exports identify the unmodified positive image even when a control arm later chooses a declared wrong build.

Run Verification's command unchanged from that clean Legion clone:

```bash
test -n "$PRIVACY_E2E_HEAD" && test -n "$PRIVACY_E2E_BASE" && test -n "$PRIVACY_E2E_EVIDENCE_DIR" && test -n "$PRIVACY_E2E_PRIVATE_WATCH_IMAGE" && test -n "$PRIVACY_E2E_PRIVATE_WATCH_REVISION" || { echo "missing real-watch integration input"; exit 1; }; bash scripts/e2e/project-privacy.sh --check c-return-destination-integration --head "$PRIVACY_E2E_HEAD" --base "$PRIVACY_E2E_BASE" --evidence-dir "$PRIVACY_E2E_EVIDENCE_DIR/c-return-destination-integration" --private-watch-image "$PRIVACY_E2E_PRIVATE_WATCH_IMAGE" --private-watch-revision "$PRIVACY_E2E_PRIVATE_WATCH_REVISION" --required-cases 'TestTheActualWatchUsesCurrentDestinationsForEverySave TestTheActualWatchUsesCurrentDestinationsForEverySave/cachedAIsNotRetriedAfterReturnAndRestart TestTheActualWatchUsesCurrentDestinationsForEverySave/sharedClosingWatchReadsR13AsItsOwnSubject TestTheActualWatchUsesCurrentDestinationsForEverySave/privateReturnWatchReadsR13AsItsOwnSubject TestTheActualWatchUsesCurrentDestinationsForEverySave/publicNamespacePreservationJobIsRestricted TestTheActualWatchUsesCurrentDestinationsForEverySave/privateNamespacePreservationJobIsRestricted TestTheActualWatchUsesCurrentDestinationsForEverySave/unreadableListKeepsWork TestTheActualWatchUsesCurrentDestinationsForEverySave/emptyListKeepsWork TestTheActualWatchUsesCurrentDestinationsForEverySave/membershipChangeAfterSelectionCausesFreshRead TestTheActualWatchUsesCurrentDestinationsForEverySave/successfulPushPrecedesDiskDeletion TestTheActualWatchUsesCurrentDestinationsForEverySave/returnCompletesWithCurrentBAndNoWorkLoss'
```

## Preparation and lifecycle

1. The consumer builds and locally imports its exact tested sessions image and all declared control images using its existing CI image recipe, including pinned dotfiles, leak-check and named contexts, local load and no-push checks.
   It creates kind, issuer/JWKS reachability, ServiceAccounts, stores, prepared origins, rendered resource names and the control socket.
   Preparation starts no watch or preservation Job.

2. The driver's first request is the version-only hello.
   The consumer returns the full `Scene` bootstrap before the driver reads metadata or starts backends.
   The driver validates its schema, version, source/image pairing, token references, deadline and reachability.
   The full returned object equals private `scene.json`; no second bootstrap authority exists.

3. The driver starts Dispatch, its separate broker, their stores/NATS and its API/mint and transparent fault peers.
   Listeners bind port zero on `reachable_host`, or adopt continuously held descriptors; reserve-close-rebind is forbidden.
   The driver records actual endpoints/trust/settings in one `BackendSet`, saves it privately as `backends.json` and posts that DTO, not a filename.

4. The leaf validates backends and applies the real rendered workload inputs and protected preservation config using the CI writer's kubeconfig.
   It acknowledges `configured` without starting a watch.
   Neither watch gains write RBAC for `session-preservation-config`.

5. `start` selects the declared positive/control image and starts the actual fence and watches.
   `running` acknowledges the fixture operation, not readiness, authentication, R13 success or a save.
   Those require actual observations.
   The three advance steps below operate only while an arm is running.

6. `stop` with scope `arm` stops and waits for that arm's writers, watches, fence and Jobs and returns to `configured`.
   It preserves observations and keeps the prepared infrastructure available for another isolated arm.
   New arms use distinct session/request/claim/ref identities and reset fixture state; no earlier arm's outcome is reused.
   Scene-global sequences continue across arms.

7. `stop` with scope `scene` stops the remaining consumer resources and yields `stopped`, retaining the socket and private evidence until final storage.
   The driver stops its own resources and preserves both journals and assertion artifacts.
   It sends `final` last, even for a failing attempt when the channel remains usable.
   The leaf acknowledges storage, closes the server and exits; it also closes on `run_deadline` if the driver dies.
   Teardown preserves the original failing status.

The ready phase is `prepared`, `configured`, `running` or `stopped`.
`backends` is allowed only in `prepared`; `start` only in `configured`; advances only in `running`; arm stop only in `running`; scene stop in any phase.
`ready` and observations work in every phase before final.
`final` is allowed once, only after scene stop and evidence preservation.
The leaf does not accept a second driver or replay a mutation for a duplicate request ID.
A duplicate request ID or other lifecycle violation is `409 ORDER_INVALID`, not an implicit retry.

## Socket messages and errors

The channel is HTTP/1.1 over the run-owned Unix-domain socket, with `Host: scene` and JSON `Content-Type: application/json` for bodies.
GET requests have no body.
The channel carries protocol messages only; logs go to stderr or separate files and are never parsed as protocol frames.
There is no stdio scene protocol.

Only hello omits the common headers.
Every subsequent request carries exactly these protocol headers, in addition to normal HTTP transport headers:

| Header | Value |
| --- | --- |
| `X-Scene-Version` | String `1` |
| `X-Scene-Run-ID` | Lower-case UUID of the bootstrap run |
| `X-Scene-Request-ID` | Fresh lower-case UUID for this request |
| `X-Scene-Deadline` | RFC3339 absolute timestamp no later than `Scene.run_deadline` |

Every non-hello response has exactly the common fields `adapter_version:1`, `run_id:UUID`, `request_id:UUID`, `journal_through:nonnegative integer`, plus its listed operation fields.
The run and request identities must match the request/bootstrap.
`journal_through` is the highest durably appended scene sequence at response completion; zero means no event yet.
These responses contain no pass, expected-result, destination-selection or state-selection field.

| Method and path | Request body and schema | Successful response fields beyond common envelope | Schema |
| --- | --- | --- | --- |
| `POST /v1/hello` | Exactly `{protocol_version:1}` (`HelloRequest`) | Exactly `{protocol_version:1,bootstrap:Scene}`, with no common envelope | `HelloResponse` |
| `GET /v1/ready` | None | `phase`, private absolute `scene_file` | `ReadyResponse` |
| `POST /v1/backends` | `{backends:BackendSet}` (`BackendsRequest`) | `phase:"configured"`, `backends_sha256:SHA256` | `BackendsResponse` |
| `POST /v1/start` | `{scenario:"current-destinations",arm_id:ArmID,control_id:ControlID or null}` (`StartRequest`) | `phase:"running"`, matching `arm_id` | `StartResponse` |
| `POST /v1/advance` | One exact advance body below (`AdvanceRequest`) | Current `arm_id`, requested `step` | `AdvanceResponse` |
| `GET /v1/observations?after=N` | None; exactly one nonnegative integer cursor | `events:[SceneEvent]`, `next_after:nonnegative integer` | `ObservationsResponse` |
| `POST /v1/stop` | `{scope:"arm" or "scene"}` (`StopRequest`) | `phase:"configured"` for arm; `phase:"stopped"` for scene | `StopResponse` |
| `POST /v1/final` | `{record:PhysicalRun}` (`FinalRequest`) | `record_sha256:SHA256` | `FinalResponse` |

Successful operations return HTTP 200.
Wrong version, run or order returns HTTP 409 with `VERSION_UNSUPPORTED`, `RUN_MISMATCH` or `ORDER_INVALID` respectively.
Unknown operation/step and malformed input return HTTP 400 with `OPERATION_UNKNOWN`, `STEP_UNKNOWN` or `INPUT_INVALID` respectively.
An actual infrastructure failure returns HTTP 500 `INFRASTRUCTURE_FAILED`; expiration during an accepted operation is HTTP 500 `DEADLINE_EXCEEDED` if a response can still be written.
A malformed or already expired deadline is invalid input.
Non-hello errors use `ErrorResponse`: exactly the common envelope plus `error:{code:string,message:sanitized string}` with a code from that finite set.
Version errors report the server's supported `adapter_version:1`, never adopt the rejected version.
Malformed/missing run/request headers cannot yield a trusted common envelope: return HTTP 400 and close the request; the driver treats that transport/input failure as setup failure.
A rejected hello uses `HelloError`, exactly `{protocol_version:1,error:{code,message}}`, without run/request fields.

A missing response, late response, unknown version, malformed DTO, mismatched identity/hash/step, unknown event kind or impossible phase fails the arm.
No such failure establishes a negative-control catch.
Every requester cancels at its stated deadline, fails without an implicit retry and records the real error.
The consumer derives `run_deadline` from the actual tagged CI test deadline.
Each arm records an absolute deadline at or before it; all four transition controls and their waiters use that arm deadline.
Waiters retain the real 60-second settle floor, 15-second reconciliation cadence, configured token lifetimes and production stop bounds; no accelerated clock or shorter production constant is allowed.
The wrapper gives the job enough time for these bounds rather than changing them.

For `backends_sha256` and `record_sha256`, hash the corresponding DTO (`backends` or `record`), not the outer request wrapper.
Canonical bytes are UTF-8 JSON with recursively lexicographically sorted object keys, no insignificant whitespace, no trailing newline and no ASCII escaping of non-ASCII characters.
Values in those DTOs use integers, strings, booleans and null, not floating-point numbers.
The leaf saves those same canonical DTO bytes to private `backends.json` and `physical-run.json` respectively.
The acknowledged hash must match the driver's bytes; acknowledgement means storage only, never a second verdict.

### Complete advance set

| Step and exact request | Completion acknowledged by leaf | Raw evidence, not acknowledgement |
| --- | --- | --- |
| `{step:"seed-writers",writer_plan_file:PrivatePath}` (`SeedRequest`) | Parse the private `WriterPlan` and create the actual scene-owned sessions/writers | Created resource UIDs, writer sequences and completed-write/content/ref hashes |
| `{step:"checkpoint-writes",session_ids:[distinct nonempty strings]}` (`CheckpointRequest`) | Each named fixture writer has completed and journaled a checkpoint | Actual completed-write count and content hashes; writers continue until real watch/controller shutdown |
| `{step:"restart-watch",watch:"shared" or "private",project:Project}` (`RestartRequest`) | Restart the named rendered Deployment for this run/project; wait for its replacement Pod(s) and observed image | Deployment/pod resource versions, old/new pod UIDs and `workload-image` records; a later driver-verified fresh R13 and save remain separate |

Every advance response is exactly the common envelope plus `arm_id` and `step`.
There are no other advance steps.
A project mismatch, duplicate/unknown session or writer plan outside private run storage is invalid input.
Release holds, SQL faults, project switches and membership changes are driver-owned operations, not leaf advances.
Disk deletion is never an advance step; only the real watch/controller may perform it under the behavior being tested.

## Private files and nested records

The schema is the complete literal key/type definition; this table describes each required record without a competing loose field bag.
`Commit` is 40 lower-case hex characters, `SHA256` is 64 lower-case hex characters, and `Digest` is `sha256:` followed by 64 lower-case hex characters.
`PrivatePath` is an absolute path under run-owned private storage.
`Project` uses Dispatch's uppercase project-key grammar.
URLs and endpoint fields contain no userinfo, credentials or bearer values.

| Type | Exact fields and types |
| --- | --- |
| `Source` | `peer_head`, `peer_base`, `tested_revision`: `Commit`; preserve the consumer PR head/base separately from its actual tested CI merge/tree |
| `Image` | `image_ref`: named immutable digest reference; `config_digest`, `manifest_digest`: `Digest`; `source_revision`: `Commit` |
| `ControlBuild` | `control_id:ControlID`, `overlay_sha256:SHA256`, `image:Image` |
| `RuntimeMapping` | `image_ref`, `node`, `runtime_image_id`: strings; `config_digest`, `manifest_digest`: `Digest`; records actual node import/inspection before workloads start |
| `Identity` | `namespace`, `service_account`, exact `subject`, projected `audience`: strings; exactly one of `token_request_kubeconfig:PrivatePath` or `token_file:PrivatePath` |
| `Identities` | Named `Identity` entries `shared_watch`, `private_watch`, `store_fence`, `public_job`, `private_job`, `public_job_alternate`, `private_job_alternate`, `broker_access`; `stand_ins` maps stopper names to `Identity` |
| `StandIns` | Required keys `daemon`, `scheduler`, `scheduler-transcripts`, `ci-exchange`; extra keys only for additional configured non-watch stoppers |
| `Kind` | `cluster_id:string`, `kubeconfig_file:PrivatePath`, `issuer:HTTPS`, `dispatch_audience:string`, `broker_audience:string`, `ca_file:PrivatePath`, `node_image:ImageRef`, `controller_image:ImageRef`, `crd_sha256:SHA256` |
| `RenderedResource` | `kind`, `namespace`, `name`: strings; no UID is claimed for a workload that preparation has not started |
| `Rendered` | `shared_watch`, `private_watch`, `store_fence`, `preservation_config`: `RenderedResource`; the last names protected `session-preservation-config` |
| `SessionStore` | `id`, `namespace`, credential-free `service_url`: strings; `admin_dsn_file`, `public_dsn_file`, `private_dsn_file`: `PrivatePath`; `roles:{admin:string,public:string,private:string}` |
| `Origin` | `id:"a" or "b"`, `repository:lower-case owner/name`, `https_url:HTTPS`, `credential_file:PrivatePath`; `a` is A, `b` is B |
| `CI` | `repository:owner/name`, `workflow:string`, positive integer `run_id`, positive integer `run_attempt`, `job_id:string`, `run_url:HTTPS`, `job_url:HTTPS`, `integration_decision:true`; IDs identify the actual run/job, never a unit-only substitute |
| `Scene` (`scene.json`) | `adapter_version:1`, `run_id:UUID`, `control_socket:PrivatePath`, `project:Project`, `source:Source`, `image:Image`, `control_builds:[ControlBuild]`, `runtime_mappings:[RuntimeMapping]`, `kind:Kind`, `identities:Identities`, `rendered:Rendered`, `session_stores:[SessionStore]`, `git_origins:[Origin]`, `trust_file:PrivatePath`, `reachable_host:string`, `jwks_url:HTTPS`, `kube_context:string`, `run_deadline:Timestamp`, `ci:CI` |
| `Backend` | Actual HTTPS `url`, `audience:string`, `ca_file:PrivatePath`, `account_token_file:PrivatePath`; those account files configure the driver processes, not the watches' projected credentials |
| `Trust` | Exact `issuer:HTTPS`, host-reachable `jwks_url:HTTPS`, `dispatch_audience:string`, `broker_audience:string`, `ca_file:PrivatePath` |
| `BoundEndpoint` | `component:"dispatch-store", "broker-store", "nats" or "github-api-mint"`, `host:string`, integer `port` from 1 through 65535; exactly one endpoint per component |
| `BackendSet` (`backends.json`) | `adapter_version:1`, `run_id:UUID`, `dispatch:Backend`, `broker:Backend`, `git_origins:[{id:"a" or "b"}]`, `trust:Trust`, `subjects:RenderedSubjects`, `settings:Settings`, `bound_endpoints:[BoundEndpoint]`, `observation_journal:PrivatePath`, `fault_control_socket:PrivatePath` |

`Scene` has exactly one origin for each of `a` and `b`, each with a stable fake-GitHub repository ID maintained by the driver's API fixture.
Every `Origin.repository` and URL identifies that same prepared receiver.
Session-store IDs and writer session IDs are unique within their run/arm.
Every `Identity.subject` equals `system:serviceaccount:<namespace>:<service_account>` and names an actually created ServiceAccount.
Watch and fence identities project Dispatch's audience; Jobs project the broker audience.
The private watch may obtain its ordinary broker-audience credential for the wrong-kind control through kind TokenRequest; this does not give a broker token Dispatch reader permission.

`RenderedSubjects` has exactly the same named keys as `Identities`, with subject strings instead of identity records and a typed `stand_ins` subject map.
`BackendSet.subjects` must equal the subjects prepared in `Scene`.
`Settings` has exactly the following string keys, including empty-string values for deliberately unset lists:

- `DISPATCH_OIDC_ISSUER`, `DISPATCH_OIDC_AUDIENCE`, `DISPATCH_CLOSING_CONFIRMERS`, `DISPATCH_REPOSITORY_STOPPERS`, `DISPATCH_ACCESS_ACCOUNTS`, `DISPATCH_PRIVACY_READERS`.

- `BROKER_SERVICES`, `BROKER_SERVICE_LOGINS`, `BROKER_SESSION_PRESERVE_SERVICES`, `BROKER_PRIVATE_PLACEMENT_NAMESPACES`, `BROKER_PROJECT_ACCESS_URL`.

These are the actual agreed fixture settings, not a claim that production infrastructure programs rendered here.
Issuer/audience/JWKS values match kind and the bootstrap; key routing returns kind's actual keys, never substitute signing keys.
Store and NATS addresses are the actual zero-bound listeners at `reachable_host`.
HTTPS frontends use run-owned CA trust reachable from actual workloads.
Transparent routing may bridge those addresses but cannot answer authorization.
The consumer waits for the backends handoff before starting watches or the fence.

Only the broker's declared `broker_access` subject receives the needed access-account mapping by default.
The shared watch obtains R13 solely through its exact `session-watch` confirmer subject, and the private watch solely through its exact `subject=KEY` privacy-reader mapping.
Neither watch is added to the generic access-account list.
The driver supplies valid borrowed credentials only in the corresponding control arm.
The two real preservation Job subjects map through both `BROKER_SERVICES` and `BROKER_SERVICE_LOGINS` to `legion-<lower-case key>-session-preserve`.
They receive no exchange, access-account, confirmer or reader entry and project no Dispatch credential.
Their valid broker-audience tokens must not authorize a Dispatch call.
Alternate Job identities are consumer-created, valid ordinary-service enrollments activated only in their wrong-enrollment control arm; they must not retain any binding that still makes them restricted preservation services.
Do not impose a global denial of public reads on unrelated unlisted ServiceAccounts.

### Image and writer inputs

`control_builds` contains all fifteen control IDs exactly once, with their real source revision and overlay hash.
Images may be shared only for equivalent narrow overlays, while case setups and assertion causes remain distinct.
Before workloads start, inspect each actual local build/import and establish its named reference, manifest digest, Docker/config ID and node runtime mapping.
Use the named `image_ref` accepted by the consumer's existing `workload.ValidateImage` in pods, admission and protected configuration.
A bare config digest is accepted only as one CLI identifier for the already mapped image, never as a workload reference.
The reference's digest equals `manifest_digest`; do not compare a config ID, manifest digest and runtime ID as interchangeable strings.
Record actual running pod image IDs later in `workload-image` observations, not as a bootstrap prerequisite.
Require no registry push and weaken no validation.

`WriterPlan` is exactly `{writers:[Writer]}` in the private file named by `seed-writers`.
Each `Writer` has `session_id:string`, `namespace:string`, `claim_kind:"pod-ephemeral" or "sandbox-ephemeral"`, `origin_id:"a" or "b"`, `checkout_kind:"normal", "detached", "nested" or "divergent"`, `seed_files:[{path:string,contents_base64:string,tracked:boolean}]` and positive integer `write_interval_ms`.
Seed paths are relative, non-traversing fixture paths.
The driver authors this fixture input and keeps its expected contents/hashes privately; the watch does not generate the plan.
Completed writes get monotonically increasing per-writer sequences.
A checkpoint reports completed writes without stopping the writer.
The actual watch/controller's shutdown bounds the final completed-write set.

## Journals and observations

The consumer writes one `SceneEvent` per line to private `$PRIVACY_E2E_SCENE_DIR/scene-journal.jsonl` and serves those same records through observations.
The driver writes one `DriverEvent` per line to `BackendSet.observation_journal`.
Their enclosing `Scene`/`BackendSet` fixes journal version 1; individual event records have the exact common fields below, not an extra per-line version key.
Each journal starts at sequence 1, increases by one without gaps and retains all arms of that run.
Scene and driver sequence spaces are distinct.

Every event has exactly `sequence:positive integer`, `run_id:UUID`, `arm_id:ArmID or null`, `observed_at:Timestamp`, `kind:string`, `source:{component:string,instance_id:string}`, plus its kind's fields.
Null `arm_id` is permitted only for preparation/configuration/teardown observations outside an active arm.
`source` identifies the actual observer and process/resource, never an asserted caller.
`ResourceRef` is `{kind,namespace,name,uid}`, all nonempty strings.
`Credential` is `{kind,subject}`: kind is `projected-service-account`, `broker-session`, `broker-service`, `person` or `unverified`; subject is an observed string or null only when unverified.
An `ObservationRef` is `{journal:"scene" or "driver",sequence:positive integer}`.
It must resolve to the same run and relevant arm, with preparation prerequisites explicitly shared; another run/arm cannot establish a behavior assertion.

| Scene kind | Exact additional fields |
| --- | --- |
| `kubernetes` | `verb:"ADDED", "MODIFIED" or "DELETED"`, `resource:ResourceRef`, `resource_version:string`, `phase:string or null`, `status:PodStatus, DeploymentStatus, JobStatus, ClaimStatus, SandboxStatus or empty status for ServiceAccount/ConfigMap`, `deletion_timestamp:Timestamp or null`; resource kind selects its native typed status |
| `writer` | `session_id:string`, `writer_sequence:nonnegative integer`, `completed_write_count:nonnegative integer`, `content_sha256:SHA256`, `refs:[{ref_sha256:SHA256,object_id:40- or 64-hex Git object ID,content_sha256:SHA256}]` |
| `git-receive` | `origin_id:"a" or "b"`, `receive_sequence:positive integer`, nonempty `refs:[{ref_sha256:SHA256,old_object_id:Git ID,new_object_id:Git ID,content_sha256:SHA256}]`, `result_status:"accepted" or "rejected"`; source is the real prepared receiver |
| `workload-image` | `pod_uid:string`, `requested_image_ref:ImageRef`, `runtime_image_id:string`, `config_digest:Digest`, `manifest_digest:Digest` |
| `workload-request` | `observation_ref:ObservationRef`, `credential:Credential`, `method:string HTTP method`, `route:string`, `status:integer HTTP status`, `request_sequence:positive integer`; the reference points at the authoritative driver-side boundary record |
| `infrastructure-error` | `operation:string`, `code:string`, sanitized `message:string`, `resource:ResourceRef or null`; never an expected-case result |
| `checkpoint` | `checkpoint:CheckpointName`, nonempty `observation_refs:[distinct existing sequence integers]`; no verdict or expected value |

The typed Kubernetes status records use the resource's actual native phase, conditions, counts and container/image state fields declared in the schema.
They are status-field records, not a serialized arbitrary API object or fixture-invented success flag.
Only those declared status fields enter this protocol; retain full native API captures privately when needed for diagnosis.
Do not copy Secret data, ConfigMap contents, seed filenames, branch names, commit messages or file-content markers into evidence.
Ref identifiers and managed-content observations are hashes; raw contents stay private.
For comparable `content_sha256`, hash the UTF-8 JSON array of `[relative path,sha256(file bytes)]` pairs for the writer's managed seed/generated files, sorted by byte-wise path, using the same canonical encoding as DTO hashes.
Compute it from actual completed writes and actual received checkout content, never from a supplied save result.
Hash a ref identifier's exact UTF-8 bytes without a newline for `ref_sha256`.

| Driver kind | Exact additional fields |
| --- | --- |
| `http` | `boundary:"dispatch" or "broker"`, `correlation_id:UUID`, `credential:Credential`, `method:string HTTP method`, `route:string`, `status:integer HTTP status`, nullable `code:string`, nullable `project:Project`, nullable `repositories:[Repository]`, nullable `transition:{state:"public", "closing" or "private",closing_since:Timestamp or null,public_since:Timestamp or null}`, nullable `resolved_service:string`, `target_repositories:[Repository]`, nullable `source_kind:string` |
| `fault` | `fault:"release-hold", "r13-before-execution" or "r13-after-first-row"`, `action:"armed", "reached" or "released"`, `correlation_id:UUID`, `project:Project` |
| `leaf-exchange` | `request_id:UUID`, `method:"GET" or "POST"`, `path:string`, `status:integer HTTP status`, `journal_through:nonnegative integer`; records the leaf sequence barrier returned by that exchange |
| `infrastructure-error`, `checkpoint` | Same exact fields as their scene counterparts, referring to this journal's sequences |

The HTTP recorder records only verified identity and actual boundary response facts.
A frontend cannot call a claimed JWT subject verified; authoritative credential/service decisions come from the real Dispatch/broker authentication/enrollment boundaries.
`repositories:null` means this record has no list answer; `[]` means an actual successful empty answer, never an unreadable one.
A broker request's correlation ties watch selection, enrollment, the broker's independent fresh R13, refusal or permit and the actual Git receive together.
A sanitized record contains no bearer or minted token value.

`GET /v1/observations?after=N` returns an ordered contiguous page of scene events with sequence greater than N, with at most 500 events per page.
`next_after` is the last returned sequence, or N for an empty page; it never exceeds `journal_through`.
The driver drains to the reported watermark and continues observing until its bounded predicates finish.
A cursor beyond the current watermark is `400 INPUT_INVALID`.
Unknown kinds, missing sequences, a backwards watermark and unresolved observation references fail the arm.
Timestamps from different observers alone do not establish causality: use completed operation barriers, request correlations, UID matches and journal sequences.
A successful Git receive must be durably journaled before the real controller is allowed to observe that receive's completion, so its later matching deletion can be ordered without comparing unrelated clocks.

### Checkpoints and all eleven identities

The finite checkpoint set is:

`prepared`, `backends-configured`, `workloads-observed`, `writers-seeded`, `writes-checkpointed`, `watch-r13-observed`, `public-job-observed`, `private-job-observed`, `job-enrollment-observed`, `broker-r13-observed`, `destination-refused`, `repository-read-failed`, `repository-read-empty`, `watch-restarted`, `destination-permitted`, `git-receive-observed`, `claim-deletion-observed`, `transition-confirmation-observed`, `return-complete-observed`.

The consumer emits preparation/backend/workload/writer/Job/image/Git/Kubernetes checkpoints from its actual observations.
The driver emits HTTP, enrollment, R13, destination, confirmation and return checkpoints from its actual backend records.
Each checkpoint's `observation_refs` names earlier records in the same journal, never another checkpoint as the sole basis for a behavior result.
For enrollment the consumer observes the Job UID/account while the driver observes its resolved broker enrollment; both halves are required.
`prepared`, `backends-configured` and `workloads-observed` are prerequisites for each arm, not case results.

Let `T` denote the exact full prefix `TestTheActualWatchUsesCurrentDestinationsForEverySave`.
Each `T/<child>` below is the full identity obtained by replacing `T` with that prefix, not an alternate short identity.
All rows use scenario `current-destinations`; each positive child seeds and checkpoints the real writers and runs every listed assertion.

| Identity | Operations and required actual checkpoints/assertions | Matching control IDs |
| --- | --- | --- |
| `T` | Run every child in positive and all applicable control arms; require all child terminal results and observation halves | All fifteen |
| `T/cachedAIsNotRetriedAfterReturnAndRestart` | `seed-writers`, `checkpoint-writes`, real return with B current, `restart-watch` private; `writers-seeded`, `writes-checkpointed`, `watch-restarted`, fresh own-subject `watch-r13-observed`, `destination-refused` for A, `destination-permitted` for B, `git-receive-observed`, `return-complete-observed` | `restore-old-list`, `skip-reread-after-restart` |
| `T/sharedClosingWatchReadsR13AsItsOwnSubject` | Seed/checkpoint, real closing; shared `watch-r13-observed` with successful 200 under its own projected subject, `public-job-observed`, `job-enrollment-observed`, `git-receive-observed`; neither access-account nor private-reader mapping grants it | `shared-access-account`, `shared-private-token` |
| `T/privateReturnWatchReadsR13AsItsOwnSubject` | Seed/checkpoint, real return/private restart; private `watch-r13-observed`, `watch-restarted`, `private-job-observed`; privacy v1/v2 and own-key v1 R13 use its own projected subject, never its ordinary broker token | `private-access-account`, `private-shared-token`, `private-broker-token` |
| `T/publicNamespacePreservationJobIsRestricted` | Actual public writer/Job; `public-job-observed`, `job-enrollment-observed`, `broker-r13-observed`, actual permitted/refused releases; restricted service permits a one-repository GitHub profile from `github-app`, rejects invalid type/target and unreadable R13; no Dispatch credential/call | `public-job-unrestricted` |
| `T/privateNamespacePreservationJobIsRestricted` | Repeat every public-Job enrollment/release/no-Dispatch assertion independently for the actual private Job; `private-job-observed`, `job-enrollment-observed`, `broker-r13-observed` and its own release records | `private-job-unrestricted` |
| `T/unreadableListKeepsWork` | Prove each subject's real R13 200 before faulting its authenticated repository read; `watch-r13-observed`, `writes-checkpointed`, `repository-read-failed`, retained matching claim/disk and absent preservation Job; remove fault and recover | `continue-unreadable` |
| `T/emptyListKeepsWork` | Reach an actual public/return R13 `[]` with work needing preservation; `repository-read-empty`, retained matching claim/disk and absent Job; restore real membership, then `git-receive-observed` | `continue-empty` |
| `T/membershipChangeAfterSelectionCausesFreshRead` | Seed/checkpoint; driver holds real release after selection, changes membership, releases hold; ordered `watch-r13-observed`, `job-enrollment-observed`, `broker-r13-observed`, `destination-refused`, fresh `watch-r13-observed`, `destination-permitted`, `git-receive-observed`; no leaf selects a target | `skip-reread-after-refusal` |
| `T/successfulPushPrecedesDiskDeletion` | Seed/checkpoint; `writes-checkpointed`, actual accepted `git-receive-observed` before matching-request/UID `claim-deletion-observed`; no delete advance | `delete-before-push` |
| `T/returnCompletesWithCurrentBAndNoWorkLoss` | Seed/checkpoint, real return and private restart; every completed write/content/ref reaches B in `git-receive-observed`, matching `transition-confirmation-observed`, real `return-complete-observed`, no retained unsaved disk or lost work | `restore-old-list`, `premature-return-confirmation`, `lose-completed-write` |

An absent Job or retained claim requires a successful actual Kubernetes observation over the bounded attempted-save interval; absence of an event, observer outage or a session with no work proves nothing.
The broker performs a fresh independent R13 check for each restricted release and its relevant cached upstream request, not a kept watch answer.
A membership refusal causes a new watch read, not indefinite retry of a cached destination.
No child may pass from a Go PASS line, a sibling's result, a checkpoint name or a peer-authored success answer.

## Scenario and wrong-build identifiers

The only scenario ID is `current-destinations`.
The positive `arm_id` is `positive` with `control_id:null`.
Each control arm has exactly `arm_id:"control:<control_id>"`, where `<control_id>` is one of the following IDs.
Run/request UUIDs and distinct writer/claim identities separate attempts and arms.

| Control ID | Only wrong behavior removed or substituted |
| --- | --- |
| `restore-old-list` | Restore old ConfigMap/private destinations after real return/restart |
| `shared-access-account` | Shared watch uses a valid access-account credential |
| `shared-private-token` | Shared watch uses the valid private-watch projected token |
| `private-access-account` | Private watch uses a valid access-account credential |
| `private-shared-token` | Private watch uses the valid shared-watch token |
| `private-broker-token` | Private watch uses its valid ordinary broker token for Dispatch; demonstrate that token's own permitted path verifies |
| `skip-reread-after-restart` | Reuse selection after actual Deployment restart |
| `skip-reread-after-refusal` | Reuse selection after real broker membership refusal |
| `continue-unreadable` | Continue from old data after the intended authenticated R13 database/read fault |
| `continue-empty` | Choose a destination despite an actual empty R13 list |
| `delete-before-push` | Delete/acknowledge retained disk before successful actual push |
| `public-job-unrestricted` | Actual public Job uses a valid alternate ordinary enrollment rather than restricted preservation service |
| `private-job-unrestricted` | Same valid wrong enrollment under the actual private Job's alternate subject |
| `premature-return-confirmation` | Confirm return before actual preservation completes |
| `lose-completed-write` | Omit a completed writer write from received refs while otherwise completing |

Control builds change only the protected selection, freshness, credential choice, enrollment or deletion/confirmation ordering.
Issuer, broad profile access, kind trust, valid authentication and unrelated admission stay intact.
Wrong enrollment must authenticate and get its intended profile access; its actual service/scope assertion must fail even if push succeeds.
Wrong-credential controls must fail the matching verified credential/subject/kind assertion, not an unrelated boot/auth error.
Build, startup, timeout, transport and infrastructure failures never count as caught wrong behavior.
A control arm succeeds as a control only when the same matching behavior assertion fails for the intended reason with raw evidence.

## Four real transition controls

The driver seeds one fixture project with default repository A and no issue-level repository overrides.
The private epoch admits A; both A and B are the consumer-prepared origins with stable fake-GitHub IDs.
Leaving current membership does not remove a historical admission while private.
Only the real return changes R13 back to the current public member set.
The HTTP routes below are real Dispatch or approved switch-harness routes, not socket state-selection commands.

### A leaves current membership

The driver, as the existing authorized fixture person, sends `PUT /api/v1/projects/{KEY}/default-repository` with exactly `{repo:null}`.
The actual response is HTTP 200 `{project:KEY,repo:null}` from `putProjectDefaultRepository` in `packages/envoy/internal/dispatch/api/project_default_repository.go`.
The driver waits for the committed response and a current-member read showing no A, with no issue overrides.
While private, fresh R13 must still show historical A.
Both the request and observation expire at the recorded arm deadline.
No direct SQL membership rewrite is allowed.

### B becomes current

The driver sends `POST /api/v2/projects/{KEY}/privacy/repository-joins` with `{repository:B}`.
The actual HTTP 201 or existing-join 200 response is `{project,repository,repository_id,requested_at,state,confirmations}`.
Each required stopper then sends `PUT /api/v2/projects/{KEY}/privacy/repository-joins/confirmations/{stopper}` under its actual declared subject.
Its exact request is `{repository:B,requested_at:<exact join instant>,count:<actual fixture inventory count>}`.
Its actual HTTP 200 response is `{project,repository,requested_at,stopper,count,confirmed_at}`.
After join readiness, the driver as the fixture person sends the default-repository PUT with `{repo:B}` and receives HTTP 200 `{project,repo:B}`.
The driver waits for join state `ready`, successful membership commit and fresh R13.
A can remain historically admitted while private.
Merely requesting or readying a join is not membership.
Every call and waiter expires at the recorded arm deadline.

### Return to public

The driver as the harness owner sends `POST /harness/projects/{KEY}/public` through real `access.SetVisibility`.
The request body is empty, and the response is the actual privacy answer described below or the real Dispatch refusal.
The driver follows with `GET /api/v1/projects/{KEY}/privacy` and fresh `GET /api/v1/access/projects/{KEY}/admitted-repositories`.
It waits for public state and new current `public_since`, R13 containing B not A, actual B save and real return confirmations.
The real watch and fence own their work; stand-ins cannot confirm for them.
Both the requests and waiter honor production settle/stop/token bounds within the recorded arm deadline.

### Private-watch restart

The driver sends leaf `POST /v1/advance` with exactly `{step:"restart-watch",watch:"private",project:KEY}`.
`AdvanceResponse` contains only the common fields, current `arm_id` and `step:"restart-watch"`.
The consumer waits for replacement Deployment/pod state and records old/new pod UIDs and running images.
The driver separately waits for own-subject fresh R13 from the new UID and the resulting actual save.
Both sides stop at the transmitted arm deadline.

### Real response fields and confirmations

Repository names are canonical lower-case `owner/name` strings and repository IDs are verified positive GitHub integer IDs.
The join's `state` is `pending` or `ready`.
Its `confirmations` is an array of `{stopper:string,count:integer 0..2147483647,confirmed_at:Timestamp}`.
`requested_at` is the actual UTC instant with nine fractional digits and zero precision below microseconds; never invent it for a confirmation.
Repeat the real join read until all currently required repository-scoped stoppers have confirmed that exact repository/id/request generation, bounded by the arm deadline.
A repeated join POST may read that existing join but must not create a substitute generation.
A refused membership write does not count as B becoming current.
The default-repository route's source declaration is `packages/envoy/internal/dispatch/api/route_api_v1_projects_{key}_default-repository+put.go`.
The join and harness controls follow the repository-join and switch-harness contracts implemented with that driver, not hypothetical new routes.

The privacy answer is `{project:KEY,state:"public" or "closing" or "private",closing_since:Timestamp or null,confirmations:[ClosingConfirmation],public_since:Timestamp or null,return_confirmations:[ReturnConfirmation]}`.
A closing/private answer additionally has `admitted_repositories:[{repository,repository_id}]` and `repository_joins:[{repository,repository_id,requested_at,state,confirmations}]`; public answers omit these two fields.
Each closing confirmation is `{stopper,closing_since,confirmed_at}` with `repositories:[Repository]` for repository-scoped stoppers and `resources:nonnegative integer` for configured counted stoppers where their route requires it.
Each return confirmation is `{stopper,public_since,confirmed_at}`.
Fresh successful R13 has exactly `{project:KEY,repositories:[sorted distinct Repository]}`, with `[]`, never null, for an empty set.
Missing project, join/auth/input refusals and database failures retain the real routes' status/code/body; they are not rewritten into successful fixture responses.

The driver supplies only the configured finite non-watch confirmations: `daemon` closing/return, `scheduler`, `scheduler-transcripts`, `ci-exchange` when needed and any additionally declared non-watch stopper.
Use each real route, credential kind and exact transition/repository generation.
Closing confirmations use `PUT /api/v2/projects/{KEY}/privacy/confirmations/{stopper}` with the actual `closing_since` and its required repository/resource fields.
Return confirmations use `PUT /api/v2/projects/{KEY}/privacy/return-confirmations/{stopper}` with `{public_since:<actual>}` and return `{project,stopper,public_since,confirmed_at}`.
Only daemon and store-fence are return stoppers; the driver never impersonates store-fence or session-watch.
The real broker supplies count/fence state and its own confirmation path.
Return completion requires matching current return confirmations and actual no-work-loss preservation, not public state alone.

### Holds and faults

| Injection or operation | Owner and concrete boundary | Required evidence and release |
| --- | --- | --- |
| `release-hold` for membership race | Driver-owned transparent broker HTTPS frontend holds the actual Job release after watch selection but before forwarding to the broker and before its independent R13 read | Driver journal `fault` armed/reached/released with the same correlation ID; change current membership through real routes while held, then forward that same request; broker's fresh read/refusal and the next fresh watch read are separately observed |
| `r13-before-execution` / `r13-after-first-row` for unreadable list | Driver-owned statement-specific PostgreSQL proxy on Dispatch's actual admitted-repositories read, after successful caller authentication/middleware | Reach intended statement boundary, disconnect before execution or after RowDescription plus one real DataRow; record correlation/fault point and real `503 DATABASE_UNAVAILABLE` without successful/partial repository list; remove fault and observe recovery |
| Empty list | Driver clears the default through the real default-repository route in the public/return state with no issue overrides | Actual R13 200 `[]`, retained work and absent Job, then real membership restoration and recovery; no injected list answer |
| Closing/private/public and A/B membership | Driver's real Dispatch/harness routes above | Actual privacy/repository responses and generations; no direct SQL state/membership rewrite |
| Watch restart, seed/checkpoint | Consumer, only through the three finite advance messages | Actual UIDs, Deployment/pod state and completed writes; no synthesized read/save result |
| Wrong image/credential/enrollment | Consumer selects the declared control image at `start`; driver configures valid run-owned control credentials/enrollment for that arm only | Exact overlay/image/source mapping and successfully authenticated intended wrong behavior; no production grant or global policy relaxation |
| Push/deletion/return ordering | No injection that performs the protected operation; real Job, Git receiver, watch/controller and store fence | Accepted actual refs/content, matching resource UID deletion and exact transition confirmations |

The driver's `fault_control_socket` is its private internal injector handle, not another leaf API or a consumer-owned fault endpoint.
This publication defines no callable fault-server endpoint and grants no consumer authority to set a result.
The driver journals its internal hold/fault actions with `FaultEvent`; actual driver implementation owns that control mechanism.
A hold times out and is released during teardown at the arm deadline; an unreached hold is setup failure, not a catch.
Before any read-fault arm, require actual successful R13 200 from each watch subject.
Issuer, JWKS or authentication failure cannot substitute for an unreadable repository-list case.

## Final manifest and terminal accounting

`PhysicalRun` is the driver-written `physical-run.json` sent as `FinalRequest.record` after stop/evidence preservation.
It has exactly these keys:

- `adapter_version:1`, `run_id:UUID`, `check:"c-return-destination-integration"`, `scenario:"current-destinations"`.

- `legion:HeadPin`, `consumer:Source`, `image:Image`, `control_builds:[ControlBuild]`, `runtime_mappings:[RuntimeMapping]`, `running_images:[WorkloadImageEvent]`, `rendered_subjects:RenderedSubjects`, `backends_sha256:SHA256`, `ci:CI`.

- `commands:[[string argv...]]`, `started_at:Timestamp`, `finished_at:Timestamp`, `arms:[ArmRecord]`, `cases:[CaseResult]`, `journals:[JournalFile]`, `artifacts:[EvidenceFile]`, `summary:{passed,failed,skipped,missing}` with nonnegative integer counts.

`ArmRecord` is `{arm_id,control_id,started_at,finished_at,deadline,status,scene_through,driver_through}`.
IDs obey the start-request pairing; times are timestamps or null for unstarted/uncompleted arms, and `deadline` is a timestamp.
`status` is `completed`, `failed`, `setup-failed` or `missing`; watermarks are nonnegative integers.
There is exactly one record for positive and each of the fifteen control arms, including explicit missing/failing arms.

`CaseResult` is `{case_id,positive:Outcome,controls:{<required control id>:Outcome,...}}`.
The schema fixes the exact required control keys for each case in the case map, including all fifteen for the parent.
There is exactly one result for each of the eleven canonical identities.
`Outcome` is `{status,reason:string,observation_refs:[ObservationRef],evidence:[EvidenceFile]}`.
Positive status is `passed`, `failed`, `setup-failed` or `missing`; control status is `caught`, `not-caught`, `setup-failed` or `missing`.
Every passed/caught outcome requires resolvable raw observations and evidence for the actual matching assertion.
An infrastructure failure cannot be called caught.
`EvidenceFile` is `{path:relative non-traversing sanitized evidence path,sha256:SHA256}`.
`JournalFile` is `{journal:"scene" or "driver",file:EvidenceFile,through:nonnegative integer}`; one entry for each complete preserved journal.
No evidence reference points to private credential storage.

The driver also writes the process driver's `manifest.json`, `cases.jsonl` and `summary.json`, referenced by `artifacts`.
These preserve source/input bytes and hashes, pushed head/base and remote/submission provenance, binary/VCS stamps, dependency/toolchain/image digests, commands, process identities, actual endpoints, configuration/overlays, time bounds, expected predicates and sanitized actual terminal assertions.
`PhysicalRun` is the paired-scene manifest, not a replacement for those process-driver records.
Its summary counts the eleven canonical case outcomes, so passed + failed + skipped + missing equals eleven, skipped must be zero, and parent failure follows any failed/missing child or ineffective/missing control.
A full passing attempt has eleven passed cases, zero failed/skipped/missing, every required positive assertion passing and every matching control caught for its intended reason.
No attempt combines cases from different runs.

Only the driver computes outcomes after both its HTTP/broker assertions and actual consumer watch/Job/Git/Kubernetes assertions finish.
The consumer's final acknowledgement stores that record and its hash without adding a verdict.
Both issues may reference the same physical CI job but each records its own tested head and result.
A later pushed head affecting this scene needs a new supplied pin/head-base pair and labelled paired synchronization run.
No merge, published image or production deploy substitutes for that run.

## Authored definitions, captures and publication order

The fifteen normative authored JSON examples live in [`lib/project-privacy/contract-examples/`](lib/project-privacy/contract-examples/):

`scene-v1`, `backends-v1`, `ready-prepared`, `backends-configured`, `start-positive`, `start-control`, `advance-seed`, `advance-checkpoint`, `advance-restart`, `observations-events`, `stop-arm`, `stop-scene`, `error-input`, `error-version`, `error-infrastructure` (each with `.json`).

Each has `metadata:{name,classification:"authored-interface-definition",adapter_version:1,runtime_capture:false}`, `documents:[{schema,value}]` and `exchanges:[{operation,request,response}]`.
A document's `schema` names its exact `$defs` type.
An exchange request is `{method,path,headers,body}` and response is `{status,body}`; a bodyless GET is represented by null only in this example wrapper.
The wrapper is not sent over the socket.
`scene-v1` also defines the pin, writer plan and version-only hello; `stop-scene` includes the final-record exchange; `observations-events` includes independent driver journal shapes.
The three error examples intentionally show rejected inputs inside their typed example exchanges.
Symbolic fixture addresses, commits, hashes, timestamps and UIDs are definitions, not captures, replay evidence or claims those resources existed.
Examples are independent shapes, not one executable transcript; their per-message watermarks do not establish ordering across files.
The final-record example explicitly reports missing cases rather than inventing a passing run.

Publish the complete document/schema/examples before implementing the producer.
After actual processes exist, the capture helper records the real hello/descriptor/backends, every operation and supported event/error shape, with producer command and source versions.
Sanitize and commit those captures separately under `scripts/e2e/lib/project-privacy/testdata/return-scene/` **before** implementing the matching reader against them.
Normal runtime proof compares committed captures and writes fresh observations outside the clean tree.
Authored definitions cannot replace captures, actual three-step/restart/ownership process assertions or the paired CI result.
The protocol's pushed commit, exact paths and command are the interface handoff; real help follows only with its implementing executable.
