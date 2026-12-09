# Private sole-health eligibility proof, revision 1

This format establishes whether only the runner's anonymous health GET can use anonymous GitHub API access on one actual runner machine. It does not establish an API42 budget pass.

- Schema file: `sole-health-proof.schema.json`.
- Schema ID: `https://schemas.example.invalid/legion/api42/integration/v1/sole-health-proof.schema.json`.
- Schema language: JSON Schema draft 2020-12.
- Root header: `schema_id` equals that ID. `schema_revision` is the integer `1`.
- Dependencies: this fixed catalogue's `common.schema.json` and `invocation-proof.schema.json#/$defs/SourceBytes`.
- Governing requirements: `../v48/spec48-body.md`, R5 and “Which call sites”.
- Governing checks: `../v48/verif47-body.md`, `c-records`, `c-ceiling`, `c-replay`, and the recorder-only coverage boundary.
- Unchanged accounting: `../v47/reviewed/con-v42.md`, budget ownership, Background manifest, Observation coverage, and Accounting output.
- Producer direction: [the architect's exact ruling](https://dispatch.internal.example/issues/ACME-1012/comments/61dc0444-91ca-53c6-9ebe-08ec8e27ee34).

No qualifying captured EvidenceRef exists for this entry in the current integration packet. This appendix defines the payload, not a captured proof. Diagnostics, approvals, hashes, check names, and sole-caller flags do not replace the required source evidence.

## Supplier, readers, and delivery order

| Actor | Required work |
| --- | --- |
| ACME-1012's `t-runner-boundary` census and classification work | Supplies the checked workflow, caller census, caller classifications, runner source, actual machine binding, retained independent traces, and explicit unknowns. |
| ACME-1012's private manifest producer | Supplies the normalized files below. Binds every caller to the unchanged background manifest. Retains other anonymous callers and unbounded shared-IP background. |
| Producer's `t-runner-boundary` checker | Validates structure. Independently repeats the source, graph, authentication, machine, trace, and manifest predicates in this appendix. |
| Producer's `c-records` and `c-ceiling` readers | Read the actual source/run/job/machine binding. Preserve observed Runner requests and missing observations. This proof supplies neither check's execution result. |
| Producer's `t-replay` and `c-replay` readers | Require the published proof before applying the separate health assessment. Keep API42 physical accounting and contract verdicts unchanged. |
| Pod accepting the producer proof | Fetches the exact private EvidenceRef files. Checks source and artifact digests, actual run provenance, independent checker inputs, and the expected head. Does not infer an actual run from document approval. |
| Independent checker | Opens pinned code, census, classification, machine, and trace bytes. Reconstructs the complete source relation. Does not accept a producer assertion or a result receipt without those inputs. |
| ACME-1016's request and numerical proof readers | Consume the fixed evidence before the corresponding proof. Recompute or independently verify the classification against its exact subject and manifest projection. Keep the separate 80% assessment distinct from API42 output. |
| ACME-1012's architect | Reviews and publishes the format in the fixed-version `api42-integration-catalogue` bundle. Supplies its actual artifact ID, version, and digests. Publishes the later captured proof references to the consumer. |

The format bundle includes this schema, this appendix, both dependencies, and the catalogue's conformance cases. Schema identifiers resolve locally. They do not identify a deployed network service.

Actual capture follows runnable implementation. Publish the source files, proof, and independent result when their own checks finish. Validate their exact source bindings first. Publication precedes producer `t-replay` and ACME-1016's corresponding request, numerical, and separate-assessment proofs. It waits for neither a complete producer replay nor issue closure.

This definition authorizes no code restart, capture, measurement, experiment, grant, API42 member, or runtime mechanism. The parent owns catalogue publication and plan order.

## Files and immutable references

A captured set uses these concrete member names:

| Member | Schema target |
| --- | --- |
| `sole-health-proof.json` | The root schema ID above. |
| `runner-machine.json` | `sole-health-proof.schema.json#/$defs/MachineBinding`. |
| `caller-census.json` | `sole-health-proof.schema.json#/$defs/SourceCensus`. |
| `caller-classifications.json` | `sole-health-proof.schema.json#/$defs/ClassificationDocument`. |
| `anonymous-trace-<n>.json` | `sole-health-proof.schema.json#/$defs/TraceDocument`. `<n>` is a canonical positive decimal integer. |
| `sole-health-check-result.json` | `sole-health-proof.schema.json#/$defs/CheckResult`. |

The normalized files are source maps, not independent evidence of their own claims. Their references select earlier retained raw bytes. The independent checker must verify those bytes.

Every `source_document` selects the complete JSON value in its corresponding file. Its parsed value equals `document`, including explicit nulls and array order. Reject duplicate JSON keys. A null document requires a null `source_document`. A non-null document requires a non-null source. These are semantic checks, not implicit defaults.

`SourceBytes` reuses the catalogue's exact six-field definition:

| Field | Type and rule |
| --- | --- |
| `evidence_ref` | Common `EvidenceRef`. Each file has `{artifact,version,digest}`. `version` is a positive decimal **string**. |
| `file_index` | Non-negative integer selecting `evidence_ref.files`, with zero first. Must exist. |
| `member` | Common relative `MemberName`, or null for the referenced file itself. |
| `digest` | Common `Digest` of the entire selected member's raw bytes, before selection. |
| `selector` | Exactly `{kind:"whole"}`, `{kind:"json_pointer",pointer}`, or `{kind:"lines",first,last}`. |
| `origin` | The invocation schema's closed `ArtifactOrigin`, or null. |

`EvidenceRef.digest` hashes RFC 8785 JSON of its ordered `files`. Each file digest hashes that file's raw bytes. With `member:null`, `SourceBytes.digest` equals the selected file digest. With a member, verify both the containing file and the extracted member. Reject absolute paths, traversal, duplicate archive member names, and ambiguous extraction.

JSON Pointers follow RFC 6901. Empty pointer selects the root. Line selectors use inclusive positive LF-based line numbers. A final unterminated line counts. All selected lines must exist, and `first <= last`. A selector never changes the raw member digest.

`ArtifactOrigin` has exactly `{repository_id,workflow_path,source_revision,artifact_name,artifact_id,artifact_created_at,artifact_expires_at,bound_member}`. IDs are DecimalId strings. Revision is Commit. Times are UTC timestamps, with nullable expiry. `bound_member` is the common `{payload:{run_id,run_attempt,member},digest}`. Its member and digest equal `SourceBytes.member` and `SourceBytes.digest`.

Check actual retained artifact metadata against every origin field. Verify the artifact's repository, workflow, revision, run, attempt, ID, creation time, and member. A name, URL, or hash alone is insufficient. An artifact-producing acquisition run may differ from the observed job. The raw selected records must independently identify the observed job and machine.

Non-run source files can have `origin:null`. Their immutable repository, revision, path, content, and provenance remain mandatory for code claims. Null origin cannot support a claim about actual artifact execution. Missing or expired bytes remain unavailable, even if their digest is known.

### Publication without digest cycles

Publish raw code, metadata, inputs, and traces first. Publish normalized source maps second. Publish `sole-health-proof.json` third. Publish the independent checker result last.

A file cannot reference its own digest. It cannot reference an archive containing itself, an ancestor proof, or a later result. The final enclosing EvidenceRef is external to the proof it names.
The result's `proof_ref` names the earlier proof publication. It never names the final combined reference that includes the result itself.


The existing background caller `evidence_ref` can name the proof, source maps, retained raw files, and independent result. No new outer field is added. Multiple caller rows can use that same reference. Each file gets an actual immutable artifact ID, decimal-string version, and digest at publication. This appendix invents none.

The manifest producer retains a non-reference projection before inserting the proof's final EvidenceRef. Its exact construction is defined below. This prevents a manifest/proof digest cycle.

## Exact root and shared scalar types

All declared fields are required. All new object shapes are closed with `additionalProperties:false`, except the explicit arbitrary-JSON matrix. Null is explicit. Arrays have no arbitrary maximum. Their source-defined membership follows the predicates below.

Validate schema formats as assertions, including real calendar dates and UTC timestamps. Schema checking does not perform the independent semantic checks below.

`Text` is a non-empty string. `Text?` is Text or null. `Digest` is `sha256:` followed by 64 lowercase hexadecimal digits. `Commit` is 40 lowercase hexadecimal digits. `DecimalId` is a canonical positive decimal string. `Timestamp` is the common UTC RFC 3339 type. `Source` is `SourceBytes`. `Source?` is Source or null. A set is an array of distinct Text values sorted by UTF-8 byte order.

The root contains exactly:

| Field | Type and meaning |
| --- | --- |
| `schema_id` | String constant given above. |
| `schema_revision` | Integer constant `1`. |
| `evidence_kind` | String enum `captured` or `derived_synthetic`. The latter never grants exclusion credit. |
| `producer_revision` | Commit of the private manifest/proof producer. Not a substitute for the checked head. |
| `subject` | Closed `Subject` below. |
| `identity_sources` | Array of Sources proving repository, workflow, actual run, attempt, job, event, and head identity. |
| `machine_input` | Exactly `{source_document:Source?,document:MachineBinding|null}`. |
| `census_input` | Exactly `{source_document:Source?,document:SourceCensus|null}`. |
| `classification_input` | Exactly `{source_document:Source?,document:ClassificationDocument|null}`. |
| `trace_inputs` | Array of exactly `{source_document:Source?,document:TraceDocument|null}`. |
| `manifest_binding` | Closed `ManifestBinding` below. |
| `health_observation` | Closed `HealthObservation` below. |
| `gaps` | Array of closed `Gap` rows. Empty is not a completeness assertion. |

`Subject` is exactly `{repository_id,repository_name,workflow_path,workflow_revision,head_revision,run_id,run_attempt,job_id,job_key,event_name,matrix,interval}`.

- `repository_id`, `run_id`, and `job_id` are DecimalId.
- `repository_name` is an `owner/repo` string. The immutable repository ID is the identity authority.
- `workflow_path` matches `.github/workflows/<file>.yml` or `.yaml`.
- `workflow_revision` and `head_revision` are Commit. They are not assumed equal.
- `run_attempt` is an integer of at least one. An earlier attempt cannot stand for a rerun.
- `job_key` and `event_name` are Text. A display name is not a job identity.
- `matrix` is an arbitrary JSON object, or null for a non-matrix job. This is the explicit API42 arbitrary-matrix exception.
- `interval` is the common half-open `{start,end}` UTC interval. It covers relevant setup, execution, runner lifecycle, and post-job activity.

Bind the matrix expansion to the actual `job_id`. Retain evaluated conditions and input sources. Do not infer the expansion from a display-name string. Do not narrow the interval to the recorder's lifetime to remove setup or health paths.

## Actual runner-machine source

`MachineBinding` has exactly the following fields:

| Field | Type and meaning |
| --- | --- |
| `repository_id`, `run_id`, `job_id` | DecimalId, equal to the subject. |
| `run_attempt` | Integer of at least one, equal to the subject. |
| `machine_id` | Text?, the actual machine identity in retained source evidence. |
| `runner_id` | DecimalId?, the actual runner registration where available. |
| `runner_name` | Text?, a retained label, never sufficient alone. |
| `runner_revision` | Text?, the actual runner build or revision. |
| `image_identity` | Text?, the actual immutable image/configuration identity where the census depends on it. |
| `identity_sources` | Array of Sources proving the actual job-to-machine and runner-build relation. |
| `runner_source_unit_ids` | Set of SourceUnit IDs for the actual runner build and relevant configuration. |

The checker must inspect independent job/runner metadata and the retained machine evidence. A workflow's `runs-on`, a runner label, an expected image, or job-printed machine text alone does not establish the binding.

`machine_id:null`, missing source bytes, or a source that cannot join the actual job gives no exclusion. A missing runner/image field also gives no exclusion when the census relies on it. An optional unavailable label does not invalidate another independently proved machine identity.

A machine identifier is not an egress IP. It proves neither unique egress nor an anonymous budget of its own. The proof has no unique-egress field and grants no per-job allowance.

## Closed source census format

`SourceCensus` is exactly `{subject,source_units,roots,nodes,edges,obligations}`. Its subject equals the root subject. All other fields are arrays of the closed rows below.

### SourceUnit

Each source unit is exactly `{unit_id,role,repository_id,repository_name,revision,path,format,content_digest,bytes,provenance_sources}`.

| Field | Type |
| --- | --- |
| `unit_id` | Text, unique within this census. |
| `role` | `workflow`, `reusable_workflow`, `action`, `helper`, `client`, `runner`, `image_configuration`, `generated_code`, or `external_dependency`. |
| `repository_id` | DecimalId or null for a non-repository source. |
| `repository_name` | Text or null. |
| `revision` | Commit or null for a non-Git source. |
| `path` | Common relative MemberName. |
| `format` | `yaml`, `json`, `shell`, `javascript`, `typescript`, `go`, `python`, `csharp`, `text`, or `binary`. |
| `content_digest` | Digest or null while unavailable. |
| `bytes` | Source?. Its whole-member digest equals `content_digest`. |
| `provenance_sources` | Array of Sources proving the revision/content/build relation. |

For repository code, verify repository ID, immutable commit, path, and raw file content. For generated or binary code, retain its exact content and the source/build relation needed to inspect behavior. A version label alone is insufficient. An opaque binary with no independently inspectable relevant behavior leaves that path unresolved.

The subject's workflow unit uses `workflow_revision`. Local job code uses the actual checked-out `head_revision` or its independently proved checkout revision. Pinned actions and dependencies use their actual immutable revisions. Resolve reusable workflows, composite actions, defaults, generated commands, and dependency entry points transitively.

### Nodes, roots, and edges

`CodeNode` is exactly `{node_id,unit_id,symbol,kind,site}`. IDs and `symbol` are Text. `site` is Source?. `kind` is one of `workflow_entry`, `job_entry`, `step_entry`, `action_entry`, `helper_entry`, `client_entry`, `runner_entry`, `setup_entry`, `post_entry`, `api_site`, and `non_api_exit`.

`Root` is exactly `{root_id,kind,node_id,sources}`. IDs are Text. `sources` is an array of Sources. `kind` is `job`, `runner_lifecycle`, `setup_before_instrumentation`, `post_job`, or `machine_background`.

`CallEdge` is exactly `{edge_id,from_node_id,to_node_id,kind,site,input_ids}`. IDs are Text. `site` is Source?. `input_ids` is a set. `kind` is `uses`, `exec`, `api_client`, `token_grant`, `action_token_default`, `auth_fallback`, `redirect`, `retry`, `setup`, `post`, `lifecycle`, or `dynamic_dispatch`.

Every site selects the real locus in its SourceUnit bytes. Its raw member digest equals the unit digest. No node, edge, or source row can identify only this proof as its evidence.

### Source-backed obligations

`CoverageObligation` is exactly `{obligation_id,node_id,kind,site,resolutions}`. IDs are Text. `site` is Source?. `resolutions` is a non-empty array of closed `Resolution` rows.

`kind` is `entry`, `uses`, `exec`, `direct_url`, `api_client`, `token_grant`, `action_token_default`, `auth_fallback`, `redirect`, `retry`, `setup`, `post`, `lifecycle`, `dynamic_target`, or `non_api_exit`.

`Resolution` is exactly `{kind,target_id,witness_ids}`. `kind` is `edge`, `caller`, `no_api`, `unreachable`, or `unresolved`. `target_id` is Text?. `witness_ids` is a set.

- `edge` names an edge from the obligation's node. Inspect every possible target.
- `caller` names a CallerSourceRow at the obligation's API site.
- `no_api` has null target and a verified `no_github_api` witness.
- `unreachable` has null target and a verified `entry_unreachable` witness for the exact job inputs.
- `unresolved` has null target. It prevents exclusion.

A caller resolution cannot hide a second helper or fallback target. An unresolved dynamic target remains unresolved, even if the retained trace did not execute it.

### Completeness relation

The independent checker constructs an obligation set from raw source. It does not accept the producer's obligation array as that set.

1. Derive roots from the actual workflow/job, runner build, setup, post-job hooks, and machine configuration.
2. Inspect all source reachable from those roots for the checked head and actual job inputs.
3. Enumerate each invocation, token grant, action token default, API client, direct URL, auth fallback, redirect, and retry path.
4. Enumerate relevant runner services, setup before instrumentation, lifecycle hooks, post actions, and other machine-resident callers.
5. Resolve every derived obligation to all targets, a verified terminal caller, a proved non-API exit, or a proved unreachable path.
6. Repeat until no new node, dependency, invocation site, or obligation appears.

Let `O_source` be that independently derived finite set. Let `O_payload` be the declared obligations identified by unit content digest, exact source selector, node, and kind. Closure requires exact equality `O_source = O_payload`. IDs alone do not define equality. Every edge target must exist. Every terminal API path must map to a classified caller. Every witness must resolve to the pinned raw bytes.

Require equality between independently derived roots and supplied roots too. Compare all edge targets and terminal paths, not just row counts. Cycles are permitted only when their finite distinct sites close under this relation. An unknown dynamic target, missing source, or incomplete machine-resident census prevents closure.

Do not search only for `api.github.com`. Token grants, default action tokens, indirect clients, anonymous fallbacks, `install-jj` through `mise`, and setup remain in scope. A zero trace, a gap-free recorder prefix, a successful job, or an empty obligations array cannot prove closure.

This is a source-backed completeness relation. There is no `complete:true`, `sole_caller`, check-pass, or trusted-census shortcut.

## Classification inputs, caller rows, and witnesses

`ClassificationDocument` is exactly `{subject,inputs,witnesses,callers}`. Subject equals the root subject. The other fields are arrays of these closed row formats.

`ClassificationInputRow` is exactly `{input_id,kind,name,value_state,value_label,sources}`.

- `input_id` and `name` are Text.
- `kind` is `event`, `matrix`, `condition`, `workflow_input`, `token_grant`, `environment_auth_presence`, `action_default`, `client_configuration`, `runner_configuration`, or `dependency_resolution`.
- `value_state` is `known` or `UNKNOWN`.
- `value_label` is Text?, a non-secret description of the classified value.
- `sources` is an array of Sources selecting the actual input/default/configuration bytes.

Never retain a credential value. For auth presence, retain independently supported presence/absence and the source path, not the secret. A `known` label requires source verification. An unsupported label is UNKNOWN.

`ClassificationWitness` is exactly `{witness_id,predicate,node_ids,input_ids,sources,trace_ids}`.

- `witness_id` is Text. The three ID arrays are sets.
- `sources` is an array of Sources.
- `predicate` is `entry_reachable`, `entry_unreachable`, `auth_always_present`, `anonymous_possible`, `no_github_api`, `same_machine`, `different_machine`, `runner_health_get`, or `trace_caller_join`.

The checker evaluates each predicate from the selected code, actual input sources, and applicable independent trace bytes. The predicate name is not evidence. A witness cannot cite only the normalized classification document, proof, checker result, or manifest assertion it is meant to justify.

`CallerSourceRow` is exactly:

| Field | Type and meaning |
| --- | --- |
| `caller_id` | Text, unique logical caller/path identity. |
| `node_id` | Text naming its terminal source node. |
| `origin` | `runner_health`, `job_step`, `runner_other`, `setup_before_instrumentation`, `post_job`, or `machine_background`. |
| `execution` | `reachable`, `unreachable`, or `UNKNOWN`. Reachable includes a path that can execute under the actual job inputs. |
| `authentication` | `anonymous_possible`, `authenticated_only`, `no_api`, or `UNKNOWN`. |
| `machine_relation` | `same_machine`, `different_machine`, or `UNKNOWN`, relative to the actual bound machine. |
| `method` | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS`, or `UNKNOWN`. |
| `routes` | Set of non-secret API route labels supported by source. No credentials, bodies, or sensitive query data. |
| `witness_ids` | Set of ClassificationWitness IDs. |
| `manifest_caller_id` | Text?, the unchanged background manifest caller identity where a contribution is represented there. |

Split source paths when different auth behavior needs separate classification. `anonymous_possible` includes mixed authenticated/anonymous paths and an anonymous fallback. A present token does not establish `authenticated_only`. Inspect every relevant branch, redirect, retry, token default, subprocess, and client configuration.

Every reachable caller needs verified execution, auth, and machine predicates. An unreachable caller needs a source-backed exclusion of every path for the actual event, matrix, and inputs. A skipped trace row does not prove unreachability. Unknown execution or machine relation on a potentially anonymous path cannot establish exclusion.

The health row needs all these predicates:

- `origin:runner_health`.
- `execution:reachable`.
- `authentication:anonymous_possible` with evidence that this health request is anonymous.
- `machine_relation:same_machine`.
- `method:GET`.
- A verified `runner_health_get` witness identifying the precise route and call site in the actual runner source.

A job's own anonymous GET is not the runner-health exception. A different Runner-owned caller is not the health GET. A service token with UNKNOWN owner is not anonymous merely because its repository counter debit was zero.

## Trace source format and reconciliation

`TraceDocument` is exactly `{subject,capture_sources,rows,gaps}`. Subject equals the root subject. `capture_sources` is an array of Sources for retained independent client/process observations and their acquisition scope. `rows` contains closed TraceRow objects. `gaps` contains Gap objects.

`TraceRow` is exactly `{trace_id,caller_id,machine_id,at,method,route,authentication,recorded_request,source}`.

- `trace_id` is Text, unique across the proof's trace documents.
- `caller_id`, `machine_id`, and `route` are Text?.
- `at` is Timestamp or null.
- `method` uses CallerSourceRow's method enum.
- `authentication` is `anonymous`, `authenticated`, or `UNKNOWN`.
- `recorded_request` is the common `ObservedRequestId`, or null when no recorder observation exists.
- `source` is Source? selecting the original independent trace record.

The selected raw record must establish its actual run/attempt/job, time, machine, method, route, and auth facts where claimed. Verify the recorder join when `recorded_request` is non-null. A recorder line printed by the branch is not its own independent trace.

Reconcile every retained trace request with the census and classified caller. An unmatched request creates an obligation and prevents exclusion. Contradictory raw traces invalidate the claimed classification. Preserve trace requests without recorder rows. Do not discard anonymous or interrupted requests to obtain closure.

Trace non-observation cannot prove absence of a potential caller. Missing health request traces can leave the health count UNKNOWN without invalidating separately proved source eligibility. Missing code, machine evidence, source coverage, or auth classification cannot use that exception.

No new trace collector is specified here. If the existing permitted evidence cannot prove a predicate, preserve UNKNOWN and withhold exclusion.

## Manifest and health-count binding

`ManifestBinding` is exactly `{projection_source,projection_digest,health_manifest_caller_id,subject_manifest_caller_ids,preserved_anonymous_caller_ids,unbounded_shared_ip_caller_ids}`.

- `projection_source` is Source?.
- `projection_digest` is Digest?.
- `health_manifest_caller_id` is Text.
- The remaining ID arrays are sets.

The projection is the complete API42 background manifest with only these fields removed from every applicable row:

1. Each `callers[].evidence_ref`.
2. Each `callers[].observation_coverage[].evidence_ref`.
3. Each non-null `callers[].arrival_mapping.evidence_ref`.

Remove no other field. Keep caller order, all callers, observed events, unknowns, coverage gaps, bounds, content units, mappings, and budget identities. Hash RFC 8785 JSON of this exact projection. `projection_source` selects its retained JSON copy. The digest binds the whole projection, not only the health row.

When consuming the actual manifest, compute this projection again. Require the same digest and exact subject caller joins. A reference-only change does not alter it. A count, unknown, source mapping, or caller change does.

`subject_manifest_caller_ids` contains exactly the represented callers for this subject. `health_manifest_caller_id` resolves to the health row's `manifest_caller_id`. Preserve every other anonymous caller in `preserved_anonymous_caller_ids`, including those outside this machine. Preserve every unbounded shared-IP caller in `unbounded_shared_ip_caller_ids`. Recompute both sets from the complete source inputs and manifest, not from the producer's list alone.
All IDs in ManifestBinding name background-manifest caller IDs. In CheckResult, `excluded_health_caller_ids` and `same_machine_anonymous_caller_ids` name logical CallerSourceRow IDs. Its preserved and unbounded sets name manifest caller IDs. Verify each cross-format relation through `manifest_caller_id`.


A missing manifest row does not prove no caller. A missing source caller does not become an empty manifest contribution. A retained anonymous path with no independent egress identity keeps `budget_owner_kind:unknown` and its explicit anonymous source label. An independently known egress uses `anonymous_egress`. Never assign either path GITHUB_TOKEN's allowance.

`HealthObservation` is exactly `{caller_id,state,request_count,request_trace_ids,sources}`.

- `caller_id` is Text naming the classified health caller.
- `state` is `observed` or `UNKNOWN`.
- `request_count` is a non-negative integer for `observed`, and null for `UNKNOWN`.
- `request_trace_ids` is a set of retained trace row IDs.
- `sources` is an array of Sources for the observed count or its unavailable coverage.

An observed count remains an observed count, not an automatic complete total. Preserve partial observations and their coverage gaps. A measured zero needs independent complete observation of the relevant interval. Missing observations remain UNKNOWN, not zero. The manifest's existing observed events and observation coverage retain their API42 meanings.

## Separate assessment algorithm

The independent checker receives an expected Subject, expected producer revision, pinned catalogue version, proof EvidenceRef, and actual manifest. It must not obtain expected values solely from the proof under review.

1. Validate the root and normalized source formats.
2. Fetch and verify every referenced byte, digest, selector, artifact, and source provenance needed by the claim.
3. Join repository, workflow revision, checked-out head, actual run, attempt, job, event, matrix, and machine.
4. Independently close the source census and evaluate every relevant witness.
5. Reconcile retained traces and verify the complete manifest projection and caller joins.
6. Derive the classification below. Never read it from a producer sole-caller flag.

The classifications are:

| Classification | Required predicate and result |
| --- | --- |
| `excluded` | Captured actual-source proof satisfies every subject, manifest, machine, source-closure, execution, and auth predicate. Only the verified Runner health caller can use anonymous access on that machine. The separate assessment has no anonymous product caller from this source class. This actual-source result does not represent model reuse. |
| `combined` | A verified reachable non-health anonymous-capable caller uses the same bound machine. Restore the one-IP assessment, including the health count or UNKNOWN and retained shared-IP background. Incomplete coverage remains incomplete. |
| `unknown` | Neither predicate can be proved, or an integrity/binding contradiction invalidates the inputs. Withhold health exclusion. Preserve every raw observation and unknown contribution. |

A source-proved same-machine step path that can send anonymous traffic is sufficient to withhold exclusion. Its absence from one trace cannot make it sole-health. A real anonymous step trace also establishes that combination. Health UNKNOWN enters the same IP total in either case.

`combined` takes precedence over incomplete census/auth evidence only when the independently verified positive same-machine non-health caller remains valid. Missing evidence can never produce `excluded`. Integrity failures use `unknown`, even if the payload asserts a positive caller.

Different machine IDs do not prove different egress budgets. Same-machine combination establishes a shared total, not a unique allowance. Combine independently established shared egress across machines too. Preserve unobserved shared-IP background as unbounded in raw API42 accounting. With an eligible health-only source class, that external background does not itself create an anonymous product caller in the separate assessment. With an anonymous product caller, assess the combined one-IP total, including that background.

### API42 facts and verdicts do not change

Do not edit or recompute API42 raw facts to obtain the exception. Preserve:

- Physical request counts and observed Runner-owned requests.
- Free requests, charged REST units, GraphQL points, unknown requests, and bounded units.
- Rolling peaks, reset-window peaks, content peaks, and modeled-caller projections.
- Missing contributions, observation gaps, budget identities, and applicable limits.
- Every API42 contract budget verdict and reading-demand verdict.

The separate assessment first determines whether an anonymous product caller of ours is in scope. An independently eligible health-only source class has no such caller. Its health count or UNKNOWN does not create one. Unbounded external shared-IP background alone does not decide that separate assessment. Preserve that background and the API42 contract verdict without changes.

An anonymous product step restores the one-IP assessment. Include the health count or UNKNOWN, every other in-scope contribution, and retained shared-IP background. Any in-scope unknown or unbounded contribution prevents a separate 80% pass. This includes independently identified product contributions outside the eligible health-only source class. Recompute time-window totals from retained contributions. Never subtract a scalar from a peak whose maximizing interval can change. This appendix adds no public assessment field, output schema, report member, or index member.

## Independent result and exact no-credit rules

`CheckResult` is a private receipt, not a runtime pass. It has exactly:

| Field | Type and meaning |
| --- | --- |
| `schema_id` | String constant `https://schemas.example.invalid/legion/api42/integration/v1/sole-health-proof.schema.json#/$defs/CheckResult`. |
| `checker_revision` | Commit of the independent checker. |
| `checked_at` | Timestamp of that check. |
| `subject` | The independently supplied expected Subject. |
| `proof_ref` | Common EvidenceRef or null if no proof was supplied. |
| `proof_digest` | Digest of `sole-health-proof.json` raw bytes, or null when unavailable. |
| `input_digests` | Distinct Digests of all raw and normalized files actually inspected, sorted by UTF-8 bytes. |
| `classification` | `excluded`, `combined`, or `unknown`, derived above. |
| `excluded_health_caller_ids` | Exactly the one health caller ID for `excluded`. Empty otherwise. |
| `same_machine_anonymous_caller_ids` | Exactly the verified reachable same-machine anonymous-capable caller IDs, including health when proved. |
| `preserved_anonymous_caller_ids` | Exactly the independently reconstructed preserved set. |
| `unbounded_shared_ip_caller_ids` | Exactly the independently reconstructed unbounded set. |
| `reasons` | Array of CheckReason rows, sorted as specified below. |

`CheckReason` is exactly `{code,caller_id,obligation_id}`. IDs are Text or null. Sort by code, caller ID, then obligation ID, using UTF-8 bytes and null first. Remove exact duplicate reasons. Compare expected reasons in full, not by containment.

| Code | Exact condition and credit result |
| --- | --- |
| `format_invalid` | A root, normalized document, or supplied expected scope fails its closed schema, has duplicate JSON keys, or violates a scalar syntax. Stop semantic validation. Return only this reason and `unknown`. |
| `not_captured` | `evidence_kind` is `derived_synthetic`. No exclusion credit, even if structurally valid. |
| `evidence_unavailable` | A non-null reference needed by a claim cannot supply its exact retained bytes. No credit for that claim. |
| `digest_mismatch` | An obtainable file, member, EvidenceRef, document copy, or manifest projection differs from its required digest/value. Integrity failure. |
| `binding_mismatch` | Actual source, repository, workflow, run, attempt, job, matrix, event, machine, or artifact joins disagree. Integrity failure. |
| `head_changed` | The consumer's expected checked head differs from the proof head without completed same-head revalidation for that exact expected subject. No exclusion credit. |
| `duplicate_identity` | A logical ID is repeated or two conflicting rows identify the same source locus, trace request, job, or caller. Integrity failure. |
| `source_missing` | A required census/classification document, code unit, provenance link, source selector, or witness source is explicit null or absent from a structurally permitted array. No exclusion credit. |
| `machine_unknown` | The actual job-to-machine relation is absent, null, UNKNOWN, or unsupported. No exclusion credit. |
| `census_unclosed` | An independently derived root, obligation, edge target, or terminal caller is absent, extra, or unresolved. No exclusion credit. |
| `classification_unknown` | A relevant reachable path lacks proved execution, auth, or machine classification. No exclusion credit. |
| `trace_conflict` | A retained independent trace contradicts the claimed caller/auth/machine/source relation, or contains an unmatched request. Integrity failure. |
| `health_not_established` | No unique verified runner-owned anonymous health GET joins the claimed health caller. No exclusion credit. |
| `manifest_mismatch` | The current manifest's semantic projection or caller joins differ from the claimed manifest binding, or projection evidence is absent. No exclusion credit. |
| `background_erased` | Any other anonymous caller, unknown contribution, coverage gap, or unbounded shared-IP background was omitted or excluded. Integrity failure. |
| `egress_assumption` | A machine ID, job ID, runner label, or zero repository debit is used to infer unique egress or a new allowance. Integrity failure. |
| `raw_accounting_changed` | The exception changes any raw API42 fact, missing contribution, peak, or contract verdict. Integrity failure. |

Structural failure returns the independently expected subject when that subject is valid. An invalid expected subject is an invocation error, not a fabricated valid receipt.

After structural validation, collect all independently ascertainable reasons. Do not invent derivative errors for an input that could not be read. In particular, an entirely missing census document gives `source_missing`, not a second fabricated census comparison. A missing actual machine gives `machine_unknown`. An absent manifest projection gives `manifest_mismatch`.

Use `caller_id` only when a particular caller is affected. Use `obligation_id` only when a particular independently identified obligation is affected. Whole-proof, head, manifest, and artifact errors use null IDs. An unknown health count and unbounded external shared-IP background are not eligibility errors by themselves. Retain them as Gap rows and raw contributions.

Any integrity failure, `not_captured`, or `head_changed` forces `unknown`. A verified positive same-machine non-health caller permits `combined` despite other incompleteness reasons. Otherwise, any reason forces `unknown`. `excluded` requires no reasons.

These codes are private checker codes. Do not add them to API42's public reasons enum. A consumer that cannot validate this proof withholds the exception and preserves its existing incomplete/fail handling.

`Gap` is exactly `{code,caller_id,obligation_id,detail,sources}`. IDs are Text?. `detail` is Text. `sources` is an array of Sources. `code` is `source_missing`, `machine_unknown`, `census_unclosed`, `classification_unknown`, `trace_unavailable`, `health_count_unknown`, `manifest_unavailable`, or `shared_ip_unbounded`. The checker derives omitted gaps too. An empty list grants no completeness credit.

## Same-head preservation and revalidation

Apply the existing same-head rules to each consumer. Bind the actual workflow revision and checked-out head separately. Keep exact dependency, runner, input, artifact, census, classification, trace, and manifest bytes.

A NEW ACTUAL job cannot inherit eligibility from a changed head, workflow, Runner build, machine, attempt, job, matrix, auth default, dependency, or manifest contribution. Revalidate each affected relation against that exact expected actual Subject. Supply new captured evidence when a changed runtime relation needs it. Unchanged evidence supports only predicates that remain independently verified. Missing actual-source revalidation withholds exclusion.

The recorded model-only operation is different. It can classify a modeled copy under the rules below without transferring the original actual certificate. It requires unchanged workflow/source, effective inputs, matrix, dependency/action closure, Runner build, and auth paths. It also requires the exact selected trace and frozen source/copy mapping. Its result is `excluded_model_derived`, never a new actual-source `excluded` receipt.

## Required negative and boundary cases

These are conformance requirements, not captured executions. Each row states the behavior under its stated evidence preconditions. Derived source fixtures can exercise each semantic predicate. A full `derived_synthetic` payload always returns `not_captured` and `unknown`. No fixture grants captured exclusion credit or impersonates captured evidence.

| Mutation or case | Required behavior |
| --- | --- |
| Add `sole_caller:true`, `complete:true`, or an undeclared pass field anywhere in a closed object. | `format_invalid` only. Classification `unknown`. |
| Change an EvidenceRef file version from `"1"` to integer `1`. | `format_invalid` only. |
| Substitute diagnostics, a document approval, or a checker receipt for raw code/machine evidence. | No source credit. `source_missing` or `machine_unknown` for the missing relation. Never `excluded`. |
| Keep correct digests but change repository, workflow source, head, run attempt, job, or matrix. | `binding_mismatch`, or `head_changed` for the expected-head change. `unknown`. |
| Make the machine null, or retain only `runs-on` and a runner name. | `machine_unknown`. No exclusion. |
| Delete a nested action, helper, token-default, retry, redirect, anonymous fallback, setup, or post-job obligation. | Independent source reconstruction detects `census_unclosed`. No exclusion. |
| Supply an empty caller census beside a real workflow with executable calls. | `census_unclosed`. No verified zero or sole-health claim. |
| Mark a step authenticated-only from token presence, without checking its anonymous fallback. | `classification_unknown` or `census_unclosed`, according to the missing predicate/site. No exclusion. |
| Mark a condition unreachable because one trace did not execute it. | `classification_unknown`. No exclusion. |
| Add a real retained anonymous step request absent from the caller map. | `trace_conflict`. Preserve the request and UNKNOWN coverage. |
| Prove health-only eligibility from complete source and machine evidence while health count is UNKNOWN. | Eligibility can be `excluded` for captured evidence. Preserve raw UNKNOWN and API42 verdicts. Health UNKNOWN alone does not block the separate assessment. |
| Add a verified same-machine anonymous step caller, with a known health count. | `combined`. The same IP total includes both contributions. |
| Add that caller while health count is UNKNOWN. | `combined`. The same IP total contains health UNKNOWN and cannot become a passing known total. |
| Keep an independently eligible health exclusion but add another in-scope unknown anonymous contribution. | Exclusion affects only health. The separate 80% assessment remains incomplete. |
| Keep an independently eligible health-only source beside unbounded external shared-IP background. | The source class has no anonymous product caller in the separate assessment. External background alone does not decide it. Preserve raw background and the API42 verdict. Adding an anonymous product caller restores the combined one-IP assessment, including health count or UNKNOWN and that background. |
| Give another machine a different machine ID but the same independently established egress. | Combine the shared egress. Do not create a second allowance. |
| Infer one unique egress per machine or job. | `egress_assumption`. `unknown`. |
| Remove another anonymous caller, its UNKNOWN, or its unbounded background to obtain a pass. | `background_erased`. `unknown`. |
| Alter raw counts, charges, peaks, missing contributions, or an API42 verdict for the exception. | `raw_accounting_changed`. `unknown`. |
| Subtract health from the entire anonymous peak without recomputing the separate assessment's windows. | Reject the separate assessment. Keep API42 peaks unchanged. |
| Reuse another attempt's machine/source proof, or a proof after a changed head without revalidation. | `binding_mismatch` or `head_changed`. No exclusion. |
| Reference an unavailable artifact, or substitute a new artifact with the same name. | `evidence_unavailable` or `binding_mismatch`. No exclusion. |
| Present recorder-only `c-recorder-*` as full `c-records`. | No recording-proof credit. This sole-health payload cannot supply either missing integrated check. |

Schema checking proves only structure. The independent source checks prove eligibility. The separate assessment and API42 accounting remain different computations. No runtime check, captured EvidenceRef, budget verdict, or evidence pass is claimed by these definitions.

## Model-only source-to-copy classification

This section defines a separate private model operation. It does not change the root payload or any existing definition.

Authority: [the producer's model-reuse ruling](https://dispatch.internal.example/issues/ACME-1012/comments/3e4da138-55d8-596c-afba-ae53793796ed), within [the root's scope](https://dispatch.internal.example/issues/ACME-1004/comments/f119c5c6-fbb2-5c60-a48b-1ef7596b5bf8).

The operation can reuse an independently validated source health classification for a modeled copy. It cannot certify a new actual job or machine. The original source certificate retains its repository, workflow, head, run, attempt, job, and machine fields.

The new schema targets are:

- `sole-health-proof.schema.json#/$defs/ModelCopyClassificationInput`.
- `sole-health-proof.schema.json#/$defs/ModelCopyClassificationResult`.

Both use `schema_revision:1`. Their `schema_id` equals the full corresponding schema target URI. Their `provenance` is the string constant `model_derived`.

The original actual-source checks still apply before this operation. A `derived_synthetic` actual proof cannot become captured source evidence through model reuse. An existing `CheckResult` with `unknown` or `combined` cannot become a sole-health source result through this operation.

### Exact input fields

`ModelCopyClassificationInput` is exactly:

| Field | Type and meaning |
| --- | --- |
| `schema_id` | String constant ending `#/$defs/ModelCopyClassificationInput`. |
| `schema_revision` | Integer constant `1`. |
| `provenance` | String constant `model_derived`. |
| `producer_revision` | Commit of the model-input producer. |
| `copy_identity` | Closed ModelCopyIdentity below. |
| `selection` | Closed ModelTraceSelection below. |
| `source_to_copy_relation` | Source? selecting the independently checked existing source/copy relation projection. Null gives no inheritance. |
| `source_eligibility` | Closed ModelSourceEligibility below. |
| `compared_predicates` | Closed ModelComparedPredicates below. |
| `other_anonymous_step_callers` | Array of existing CallerSourceRow values for every additional anonymous-capable step path in this modeled context. |
| `other_anonymous_step_callers_sources` | Array of Sources proving that full additional-caller census, including an independently proved empty list. |
| `health_count` | Closed ModelHealthCount below. |

`ModelCopyIdentity` is exactly `{run_identity,source_id,source_event_id,copy_identity,job_key,job_ordinal}`. The first five fields are Text. `job_ordinal` is a non-negative integer. `run_identity` is the existing accounting/event-stream identity, not an actual GitHub run ID. `copy_identity` selects the existing replayed source copy. `job_key` and `job_ordinal` disambiguate its modeled job instance.

The checker receives the expected copy identity independently from its own selected stream and workload. It must not derive the expected copy solely from this input. Reuse the existing source/copy relation. A shared `source_id` alone does not establish that relation.

`ModelTraceSelection` is exactly `{selection_rule,selection_rule_source,source_trace_id,source_trace_digest,source_trace_source,frozen_event_source}`.

- `selection_rule` and `source_trace_id` are Text.
- `selection_rule_source` and `source_trace_source` are Source?.
- `source_trace_digest` is Digest over RFC 8785 JSON of the exact selected trace entry.
- `frozen_event_source` is ModelEventSourceScaling.

The selected trace entry is the API42 Trace manifest job entry. Its full containing member is also digest-bound through SourceBytes. Verify both digests. The selected trace must match its existing `selection_rule`, source run, source attempt, source job instance, workflow, event, job, and matrix.

`ModelEventSourceScaling` is exactly `{manifest_digest,source_id,source_event_id,source_kind,scaling_rule,source_bytes}`.

- `manifest_digest` is Digest over RFC 8785 JSON of the complete frozen event-source manifest.
- `source_id` and `source_event_id` are Text.
- `source_kind` uses API42's `selected_pr`, `outside_pr`, `branch_push`, `schedule`, `manual`, `workflow_chain`, `queue`, or `carry_in`.
- `scaling_rule` uses API42's `arrival_copy`, `once_at_recorded_time`, `parent_completion`, `simulated_queue`, or `explicit_bound`.
- `source_bytes` is an array of Sources for that manifest and its external scaling evidence.

Retain the original `rule_parameters`, source event identities, count, and coverage evidence in the frozen manifest. This private projection adds no rule or event class. Apply the existing background-caller and non-arrival-run exclusions before any source-copy classification.

`ModelSourceCopyRelationRecord` is exactly `{copy_identity,source_trace_id,source_trace_digest,selection_rule,frozen_event_source_digest,source_run_id,source_run_attempt,source_job_instance_id,relation_sources}`.

- `copy_identity` is ModelCopyIdentity.
- Trace ID and selection rule are Text.
- Both digests are Digest.
- `source_run_id` is DecimalId. `source_job_instance_id` is the recorder's UUID string, or null for an unobserved/unsupported source instance.
- Source attempt is an integer of at least one.
- `relation_sources` is an array of Sources for the pre-existing mapping, frozen event scaling, and selected workload job.

`source_to_copy_relation` selects a JSON value of this type. It is a private projection of the existing relation, not a new public event or mapping field. Independently inspect its underlying mapping bytes. Verify every field against the selected stream, trace, source result, and frozen manifest.
Eligibility requires a known recorder instance UUID that matches the selected trace and its independently retained recorder-to-inventory binding. A null instance gives `source_copy_relation_invalid`, never eligibility. Keep `Subject.job_id` as the actual GitHub DecimalId. The recorder UUID and GitHub job ID are distinct identities. Never infer either from the other.


`ModelSourceEligibility` is exactly `{result_digest,result_source,original_actual_subject,original_actual_machine}`.

- `result_digest` is Digest over the original independent CheckResult's raw bytes.
- `result_source` is Source? selecting that exact CheckResult.
- `original_actual_subject` is the existing Subject, copied without changes from the validated source.
- `original_actual_machine` is the existing MachineBinding, copied without changes from the validated source proof.

The checker opens the original result and its proof/input references. It repeats or independently verifies the actual-source eligibility predicates above. A supplied result digest or an `excluded` string alone is insufficient. The result must classify the original source as `excluded` with no reasons. Its actual source proof must meet the captured-evidence requirements.

The model operation never substitutes its copy identity into `original_actual_subject` or `original_actual_machine`. A changed run ID, job ID, machine ID, attempt, repository, or other source binding is an integrity failure. Expected results retain the independently recovered original values, not the rewritten input.

### Six independently compared predicates

`ModelComparedPredicates` has exactly these six fields:

| Field | Comparison type | Compared value |
| --- | --- | --- |
| `workflow_source_revision` | ModelWorkflowSourceComparison | ModelWorkflowSourceValue or null. |
| `effective_inputs` | ModelEffectiveInputsComparison | Array of ModelEffectiveInputValue, or null. |
| `matrix` | ModelMatrixComparison | Existing arbitrary-JSON Matrix, or null for a proved non-matrix job. |
| `action_dependency_closure` | ModelDependencyClosureComparison | Array of ModelDependencyValue, or null. |
| `runner_build` | ModelRunnerBuildComparison | ModelRunnerBuildValue or null. |
| `authentication_paths` | ModelAuthenticationPathsComparison | Array of existing CallerSourceRow, or null. |

Each comparison has exactly `{source_value,copy_value,source_bytes,copy_bytes}`. Values have the type in the table. Each byte field is an array of Sources.

For each side, the first Source selects the complete typed JSON projection of that side's value. Its parsed value must equal the declared value. Other Sources retain the raw code, configuration, inputs, and mapping that justify that projection. A redundant projection document alone does not prove the predicate.

The checker reconstructs both values from those underlying bytes. It compares RFC 8785 JSON values after the declared canonical ordering. It does not trust a producer equality boolean, an `inherits` flag, or a digest with no available source. No such flag is a declared field.

`ModelWorkflowSourceValue` is exactly `{repository_id,workflow_path,workflow_revision,source_revision}`. ID is DecimalId. Path uses WorkflowPath. Both revisions are Commit. `source_revision` is the checked-out source/head revision. Verify the source value against the original Subject. Require the copy value to be identical.

`ModelEffectiveInputValue` is exactly `{name,kind,value_type,canonical_value}`.

- `name` is Text.
- `kind` is `event`, `workflow_input`, `condition`, `environment_auth_presence`, or `client_configuration`.
- `value_type` is `string`, `boolean`, `integer`, or `null`.
- `canonical_value` is a string containing RFC 8785 JSON of that scalar type.

Sort effective input rows by kind and name in UTF-8 byte order. Require unique `(kind,name)` pairs. Verify complete input coverage from conditions and reachable code. Composite event data is projected into the scalar fields that affect execution, requests, or auth. Do not omit a relevant field to obtain equality. Never retain secret values. An auth-presence value describes verified presence/absence only.

`ModelDependencyValue` is exactly `{identity,repository_id,revision,entrypoint,content_digest}`. Identity and entrypoint are Text. Repository ID is DecimalId or null for non-repository content. Revision is Commit or null for non-Git content. Content digest is Digest.

Sort dependency rows by identity and entrypoint. Require unique pairs. Reconstruct the full transitive action/helper/client/dependency closure, including generated code and defaults. Compare exact revisions and content, not only action names or mutable tags.

`ModelRunnerBuildValue` is exactly `{runner_revision,runner_binary_digest,runner_configuration_digest,image_identity,image_digest}`. Revision and image identity are Text. The other fields are Digest. Bind the source build to the original actual MachineBinding. Bind the copy build to the replay's frozen modeled context. This does not attest a newly allocated machine.

Authentication path values reuse complete CallerSourceRow values. Preserve source order and require unique caller IDs. Reconstruct reachability, fallback auth, token defaults, clients, retries, and redirects from source. A relevant UNKNOWN prevents the sole-health predicate. Another anonymous step caller prevents sole-health eligibility even when the six supplied projections appear equal.

Except for a proved non-matrix null, a null compared value is unproved. An empty byte-source list is unproved. An empty input/dependency/caller array is valid only with independent source closure for that empty set.

### Health count and modeled provenance

`ModelHealthCount` is exactly `{state,request_count,source_caller_id,source_observation,provenance}`.

- `state` is `observed` or `UNKNOWN`.
- `request_count` is a non-negative integer for `observed`, and null for `UNKNOWN`.
- `source_caller_id` is Text naming the original health caller.
- `source_observation` is Source? selecting the original health observation.
- `provenance` is the string constant `source_trace_model`.

`observed` describes the original source count only. A copied count remains modeled trace data. It is not a newly observed request count for the modeled job.

If the source count is missing, retain `state:UNKNOWN` and `request_count:null`. Do not replace it with zero or another source's cheaper count. That missing count alone does not prevent `excluded_model_derived` when source eligibility and the mapping are independently proved.

The checker verifies the count against the selected source observation. A missing source observation can justify only UNKNOWN, never an observed zero. A sourced count cannot be detached from its selected trace/source class.

### Independent model result and private reasons

`ModelCopyClassificationResult` is exactly:

| Field | Type and meaning |
| --- | --- |
| `schema_id` | String constant ending `#/$defs/ModelCopyClassificationResult`. |
| `schema_revision` | Integer constant `1`. |
| `provenance` | String constant `model_derived`. |
| `checker_revision` | Commit of the independent model checker. |
| `checked_at` | Timestamp. |
| `input_digest` | Digest of the exact model input's raw bytes. |
| `copy_identity` | Independently expected ModelCopyIdentity. |
| `source_eligibility_result_digest` | Digest of the inspected original source result. |
| `original_actual_subject` | Original independently recovered Subject, unchanged. |
| `original_actual_machine` | Original independently recovered MachineBinding, unchanged. |
| `classification` | `excluded_model_derived`, `combined`, or `unknown`. |
| `health_count` | ModelHealthCount, with source provenance preserved. |
| `excluded_health_caller_ids` | Exactly the source health caller for `excluded_model_derived`. Empty otherwise. |
| `other_anonymous_step_caller_ids` | Exact independently verified additional same-machine anonymous-capable step caller IDs. |
| `reasons` | Complete sorted array of ModelCopyReason. |

`ModelCopyReason` is exactly `{code,item_id}`. `item_id` is Text or null. A single-copy result uses null unless an actual requesting demand item is independently identified. Sort by code, then item ID, with null first. Remove exact duplicates. Compare the full expected array.

| Code | Required condition |
| --- | --- |
| `model_format_invalid` | A new closed shape, syntax, or typed value fails. Return this reason only. |
| `source_result_unavailable` | No original source result is supplied. |
| `source_result_invalid` | The source result or its captured proof cannot independently establish sole-health eligibility. |
| `source_binding_rewritten` | A supplied original actual binding differs from the inspected source certificate/proof. Integrity failure. |
| `source_copy_relation_missing` | `source_to_copy_relation` is null or no relation was supplied. |
| `source_copy_relation_invalid` | Available mapping bytes do not establish this exact source/copy/job relation. |
| `source_selection_invalid` | The selected trace violates selection_rule, selects a cheaper source, or uses an unsupported source class/context. |
| `frozen_scaling_invalid` | The frozen event-source identity, scaling, or independently expected manifest does not match. |
| `workflow_source_changed` | Independently reconstructed workflow/source revisions or repository/path values differ. |
| `effective_inputs_changed` | Independently reconstructed effective inputs differ. |
| `matrix_changed` | Independently reconstructed matrix values differ. |
| `dependency_closure_changed` | Independently reconstructed action/dependency closures differ. |
| `runner_build_changed` | Independently reconstructed Runner build/configuration/image values differ. |
| `authentication_paths_changed` | Independently reconstructed authentication-path values differ. |
| `predicate_unproven` | A compared predicate or additional-step-caller census lacks source closure or known classification. |
| `other_anonymous_step_caller` | An independently verified additional anonymous-capable step caller uses the modeled machine context. |
| `health_count_mismatch` | The modeled health count/state does not preserve the selected source observation or missing count. |
| `evidence_unavailable` | A non-null source reference needed for a claim cannot supply its bytes. |
| `digest_mismatch` | Available referenced bytes differ from their declared digest or typed projection. Integrity failure. |
| `raw_accounting_changed` | Inheritance changes modeled requests, charges, UNKNOWN, background, or an API42 verdict. Integrity failure. |
| `model_egress_assumption` | Inheritance is used to assert unique egress, empty background, an allowance, or service credit. Integrity failure. |

Collect every independently ascertainable reason. Do not cascade errors from an unavailable input into invented comparisons. Report an absent relation as `source_copy_relation_missing`, without a second relation-invalid error. An invalid trace selection suppresses derivative trace, certificate, and mapping join errors caused only by that selection. A differing compared value gives its specific changed code, not an additional `predicate_unproven` or generic unsupported-context selection error.

`excluded_model_derived` requires a valid original excluded source result, the exact checked mapping and selection, all six equal predicates, and no additional anonymous step caller. It requires an empty reasons array.

A verified additional anonymous step caller gives `combined` and `other_anonymous_step_caller`. Include the health count or UNKNOWN in the same IP total. This positive result can coexist with other incomplete predicates. Integrity failures, invalid source eligibility, invalid selection/scaling/relation, or a rewritten certificate force `unknown`. Without a verified positive caller, any unproved or changed predicate gives `unknown`.

The independent checker derives these results from pinned bytes. A result receipt without those inputs is not evidence.

### Ordering, retained accounting, and report labels

The source actual proof and independent result publish before a model input can reference them. Freeze the event-source manifest, trace selection, and source/copy relation before the model classification. Publish the private model input and independent result before the consumer's corresponding separate-assessment proof.

The dependency order remains acyclic. The original source result never references its modeled descendants. The model result references the earlier input digest, not itself. The enclosing EvidenceRef is external to all files it names.

Apply the same-head/source-preservation rules to the original certificate. Controlled model reuse adds no certificate transfer. A changed modeled context cannot inherit through a source ID or flag. Withhold the exclusion unless every new model predicate is independently proved.

Every report line that applies `excluded_model_derived` must identify the exemption as **model-derived, not measured**. Identify the source trace ID/digest, source result digest, and modeled copy through existing private evidence and report text. Add no public API42 JSON member.

All modeled requests, charges, counts, UNKNOWN values, shared-IP contributions, peaks, missing contributions, and API42 verdicts stay as the replay computes them. The model result changes only whether that modeled source class meets the separate assessment's health predicate.

Model reuse proves no unique egress IP, empty shared-IP background, per-job allowance, or reading service credit. Another anonymous product caller remains in scope. With independently proved sole-health eligibility, the separate assessment has no anonymous product caller of ours from that source class. Raw unbounded background and the API42 contract verdict remain unchanged. Other in-scope unknown or unbounded contributions retain the separate assessment's existing treatment.

### Derived model-copy cases

The original `c42-health-model-copy-` cases remain `field_schema` representation cases. Their input and expected-result documents use the ModelCopy schema targets. Well-formed semantic negatives are structural accepts with public `reasons:[]`. Their typed expected files are data, not computed results.

Their source eligibility result is a clearly derived fixture premise. It is not a captured certificate. A field-schema acceptance does not verify that premise or grant eligibility.

Those original cases represent workflow/source, effective-input, matrix, dependency, Runner-build, auth, selection, mapping, extra-step, missing-count, and certificate-transfer controls. The extra trust-flag case is a structural reject. The semantic operation below independently reconstructs predicates and compares complete expected receipts.

All declared case members are retained in `cases/health-format/model-copy/`. Wrappers use RFC 8785 canonical JSON bytes. Descriptor digests hash exact member bytes. `health-format-cases.json` retains its earlier rows and appends these cases, source files, and explicitly virtual fixture evidence.

## Semantic receipt operation

`sole_health_receipt` is a conformance operation, not a capture operation. No executor has run for these definitions.

The semantic wrappers are separate from the earlier `field_schema` cases. A future executor must calculate its result from retained inputs. It must not return a supplied expected file or accept a result flag.

### Typed documents and roles

Each semantic wrapper has exactly one document of each role below.

| Role | Schema target and use |
| --- | --- |
| `proof_input` | The root sole-health schema for `actual_source`, or `#/$defs/ModelCopyClassificationInput` for `model_copy`. This is the candidate input. |
| `expected_context` | `#/$defs/SoleHealthSemanticContext`. This supplies independent invocation values and frozen fixture facts, not an expected classification. |
| `expected_receipt` | `#/$defs/SoleHealthSemanticReceipt`. This is the independently specified whole answer. It is not an operand of the classifier. |

All targets in this section use `sole-health-proof.schema.json`. All new headers use the full target URI and integer `schema_revision:1`. The context catalogue version is string `"1"`.

Every other document has role `producer_source`. Each descriptor binds exact retained bytes with its member and digest. The descriptors include the full reference graph, including plain `proof_ref` references. The virtual artifact map resolves only to these local bytes. A `dispatch://ACME-9/artifact/fixture-...` reference has string version `"1"` and no production authority.

`SoleHealthSemanticContext` is exactly:

| Field | Meaning |
| --- | --- |
| `schema_id`, `schema_revision` | The header described above. |
| `operation_kind` | `actual_source` or `model_copy`. |
| `catalogue_version` | String `"1"`. |
| `expected_subject` | Independently supplied original Subject. It never substitutes a modeled job for the original actual job. |
| `expected_producer_revision` | Independently supplied Commit. |
| `expected_copy_identity` | ModelCopyIdentity for a model operation. Null for an actual-source operation. |
| `proof_source` | SourceBytes selecting the exact `proof_input`. |
| `background_manifest_source` | SourceBytes selecting the complete retained manifest. |
| `raw_api42_source` | SourceBytes selecting the unchanged raw budget facts and contract verdict. |
| `source_model_context`, `copy_model_context` | Sources selecting SoleHealthSemanticModelContext values. Both are null for an actual-source operation. |
| `expected_selection` | Independently frozen ModelTraceSelection. Null for an actual-source operation. |
| `expected_source_copy_relation` | Independently retained mapping source. It remains present when the candidate input omits its own mapping. Null for an actual-source operation. |
| `other_in_scope_product_manifest_caller_ids` | Independently selected product contributions outside this source class. These are not external background alone. |

The context contains no expected classification, eligibility flag, or check result. Every field is required. Nulls are explicit. Every new protocol object is closed.

`SoleHealthSemanticModelContext` retains controlled model configuration. It is exactly:

| Field | Meaning |
| --- | --- |
| `schema_id`, `schema_revision` | The full context target URI and integer `1`. |
| `fixture_provenance` | Constant `derived_synthetic`. |
| `subject` | Frozen repository, workflow, checkout, event, and matrix facts for that side of the comparison. |
| `auth_presence` | `present` or `absent`. This retains presence only, never a credential. |
| `step_auth_transport` | `forwarded` or `UNKNOWN`. This controls the modeled client's authorization-header transport. |
| `dependencies` | Complete installed dependency rows, sorted by identity and entrypoint. Each row is exactly `{identity,repository_id,revision,entrypoint,source}`. `source` selects its concrete bytes. |
| `runner_installation` | Exactly `{revision,image_identity,binary,configuration,image}`. The final three fields are Sources, not supplied digest-only comparisons. |
| `source_units` | Sources for the workflow, installed helper, and Runner code. |
| `machine_configuration` | Source selecting the finite machine/client configuration and its setup, post, background, startup, and command entries. |
| `additional_step_sources` | Complete additional step rows. Each row is exactly `{caller_id,node_id,manifest_caller_id,source}`. The source contains the step code, not a caller-classification flag. |

These contexts model finite synthetic environments. They do not assert a production image, library implementation, actual job execution, or captured machine relation. The actual-source fixtures also label their controlled machine records `derived_synthetic`. Their explicit source bytes determine the conditional source predicate. The captured-evidence requirements still determine qualification.

### Exact executor order

1. Parse the wrapper and independently supplied context. Reject duplicate JSON keys before schema evaluation. Validate their closed schemas and scalar syntax.
2. Identify the candidate input from `proof_input`. Require its schema target to match `operation_kind`. Require `proof_source` to select those exact bytes.
3. Resolve every input descriptor and reference through the retained virtual map. Verify raw digests, EvidenceRef digests, selectors, and normalized document copies. Parse every JSON input with duplicate-key rejection. Do not replace a missing source with its asserted projection.
4. Validate the candidate's structure. Structural failure stops semantic work and uses only `format_invalid` or `model_format_invalid`, as applicable. An invalid independent Subject is an invocation error.
5. Verify expected producer, original Subject, and all source joins against the independent context. For a model operation, also verify expected copy identity, selection, frozen scaling, mapping, and recorder-to-inventory binding.
6. Reconstruct roots, source obligations, callers, execution, auth, and machine relations from the retained code and configuration. Reconcile all retained trace rows. Compare the whole manifest projection and caller joins.
7. For a model operation, reconstruct both sides of all six comparisons from the raw model contexts and their selected source bytes. Compare these values with their typed projections. Independently enumerate additional steps. Do not use equality flags or the old synthetic source-result assertion as a source predicate.
8. Calculate `source_classification` before captured-runtime qualification. Preserve integrity failures and missing predicates at this stage. Calculate the conditional scope1 result from that predicate and the independent assessment scope.
9. Apply captured-runtime qualification. Produce the complete existing CheckResult or ModelCopyClassificationResult. Collect and sort all independently ascertainable private reasons.
10. Produce the closed SoleHealthSemanticReceipt and wrapper observations. Only the comparator reads `expected_receipt`. Compare the entire calculated result with the entire expected result.

For actual-source fixtures, the raw machine record supplies the two roots: job and Runner lifecycle. Empty setup, post, and machine-background entries are explicit fixture facts. The installed workflow invokes exactly the retained helper. The helper is either shell `:` or one explicit anonymous product GET. The Runner source constructs an anonymous client with redirects, proxy, cookies, and default credentials disabled.

The actual-source census contains both entry obligations, the workflow exec obligation, and the Runner lifecycle obligation. It also contains the helper terminal and health API obligations. The checker must derive these source loci again. Six matching row counts alone do not establish closure. Line selectors bind the actual source locations.

The model contexts supply independent checkout, event, environment, dependency, installation, and client facts. Reconstruct the projections as follows:

- Derive workflow/source identity from the context Subject and retained workflow source.
- Derive effective inputs from the event, token presence, and authorization-header transport. Sort the three rows by kind and name.
- Read the frozen matrix from the raw context.
- Hash each dependency's exact source bytes. Retain its installed identity, entrypoint, repository, and revision.
- Hash the selected Runner, configuration, and image bytes. Retain the installed revision and image identity.
- Read the installed helper and client configuration to derive auth paths. The token guard makes the helper unreachable when the token is absent. Unknown header transport leaves auth UNKNOWN. The changed dependency contains an unavailable command in the finite command registry, so its former API path does not exist.
- Inspect each additional step's raw code. The retained extra step has one anonymous GET and uses the same modeled machine context. Include that caller in the complete copy-side authentication projection and the separate additional-caller census.

The effective-input mutation therefore also changes reachability. The auth-transport mutation also changes an effective client input. The dependency mutation removes an auth path. Their expected private arrays contain both independently established changed codes.

The added anonymous step also changes the complete authentication-path set. Its full expected reasons include `authentication_paths_changed` and `other_anonymous_step_caller`, plus the synthetic `source_result_invalid` reason. The verified positive caller keeps the pre-credit classification `combined` despite the changed predicate. No source/projection mismatch is permitted.

The model source-unit order is workflow, installed helper, then Runner source. The finite fixture assigns `node-health` and `caller-health` to `FixtureRunner.Health`. It assigns `node-step` and `caller-authenticated-step` to the helper's curl site. These stable IDs identify source loci, not eligibility assertions.

The health row uses `witness-health` and `witness-health-machine`. The reachable helper uses `witness-step-auth` and `witness-step-machine`. The token-absent helper uses only `witness-step-unreachable`. Removing that helper's API path removes its caller row. Additional caller/node/manifest IDs come from the independent raw step mapping. The extra step uses `witness-other-anonymous-step`.

The original synthetic build digests select exact marker bytes: `fixture-runner-config-1` and `fixture-image-1`, without final newlines. Separate retained JSON files define their finite fixture behavior. These markers are not production configuration files or image binaries. The original source-result premise and its actual identity fields remain unchanged.

Trace selection and health counts are different inputs. The retained trace candidates contain three and one physical requests. The selection rule requires the compatible trace with three requests. Their recorder instance IDs are UUIDs. The actual Subject job ID remains a separate DecimalId. The selected trace's requests retain their original authenticated budget metadata. They are not relabeled health requests. The separate retained health-observation source supplies health count `3` or UNKNOWN.

### Predicate, qualification, and whole-result comparison

`SoleHealthSemanticReceipt` is exactly `{schema_id,schema_revision,operation_kind,outcome,source_classification,result,scope1}`.

- `source_classification` is the independently calculated source/model predicate. Actual-source values are `excluded`, `combined`, or `unknown`. Model values are `excluded_model_derived`, `combined`, or `unknown`.
- `result` is the complete existing CheckResult for actual-source mode. It is the complete existing ModelCopyClassificationResult for model mode.
- `scope1` uses SoleHealthSemanticScope1Result below. Its basis is conditional and precedes captured-runtime qualification.
- `outcome` describes the candidate receipt, not whether conformance comparison succeeded. These synthetic cases expect `incomplete`, except the three specified integrity controls, which expect `reject`.

Every synthetic actual-source result remains `classification:unknown` with `not_captured`. Its excluded-health list remains empty. A pre-credit `excluded` observation is not an actual-source exclusion receipt.

Every synthetic model result remains `classification:unknown` with `source_result_invalid`. Its excluded-health list remains empty. The old derived source certificate is an input assertion, not captured evidence. Its original Subject, MachineBinding, digest, and recorder UUID remain unchanged. A conditional `excluded_model_derived` predicate cannot make that certificate valid.

Missing machine evidence gives `machine_unknown`. Do not also invent caller-classification or health errors caused only by that missing relation. A wholly absent census gives `source_missing`, not a fabricated `census_unclosed` comparison. Independently ascertainable contradictions still produce their exact reasons.

A valid positive same-machine product caller permits pre-credit `combined` despite an incomplete census. A retained unmatched trace is an integrity failure and gives pre-credit `unknown`. Captured qualification never erases either observation or its private reason.

Sort CheckReason rows by `(code,caller_id,obligation_id)`. Sort ModelCopyReason rows by `(code,item_id)`. Use UTF-8 byte order and null first. Remove exact duplicate rows only. All new model controls use `item_id:null`.

For an actual-source result, `input_digests` contains every distinct input-file digest in the transitive descriptor/reference graph. Include the candidate and independent context. Exclude schemas, wrapper bytes, and expected-answer bytes. Sort the digest array by UTF-8 bytes. Do not omit a raw source because a projection exists.

Compare the complete semantic receipt, including private reasons, counts, identities, digests, ordered arrays, and scope1. Ignore only `result.checked_at` and `result.checker_revision`. Ignore no other member. Schema acceptance or expected-field containment is not equality.

The wrapper's expected value remains exactly `{outcome,reasons,item_states,observations}`. Semantic wrappers use public `reasons:[]` and `item_states:[]`. Their sole observation is `source_classification`. Compare this whole value too. The observation must equal the independently calculated receipt field.

A checker that always returns source `unknown` fails the excluded and combined controls. A checker that always returns an exclusion or a pass fails the unknown and integrity controls. All full synthetic receipts remain unqualified in both cases.

### Scope1 known answers

`SoleHealthSemanticScope1Result` is exactly the following closed object:

| Field | Meaning |
| --- | --- |
| `basis` | Constant `pre_credit_source_predicate`. This is not a captured assessment verdict. |
| `decision` | `no_anonymous_product_caller`, `incomplete`, or `undetermined`. |
| `health_state`, `health_request_count` | The retained observed count, or UNKNOWN with explicit null. |
| `included_manifest_caller_ids` | Exact contributions to the conditional assessment. |
| `excluded_health_manifest_caller_ids` | Exactly `manifest-health` for an established health-only predicate. Empty otherwise. |
| `preserved_unbounded_background_ids` | Unbounded external background retained in raw API42 accounting, whether or not a product assessment applies. |
| `other_in_scope_unknown_ids` | Independently scoped unknown product contributions outside this source class. |
| `background_manifest_digest`, `raw_api42_digest` | Digests of the unchanged complete source inputs. |
| `contract_verdict` | The unchanged raw API42 contract verdict. Every new case retains `incomplete`. |

For health-only source predicates, external background alone gives `no_anonymous_product_caller`. This is not an 80% pass. Health UNKNOWN remains UNKNOWN. Raw background remains unbounded. The API42 contract verdict remains incomplete.

For combined source predicates, include health and the verified product caller in the one-IP assessment. Include shared-IP background too. Known health counts do not bound that background. UNKNOWN health counts add another unresolved contribution. These cases therefore give `incomplete`.

An independently scoped unknown product contribution also gives `incomplete`, even beside an eligible health-only source class. An unknown source predicate gives `undetermined`. Its empty conditional inclusion/exclusion lists mean scope is undecided, not that raw callers disappeared.

Derive the conditional scope from the manifest's budget identity, never from machine or job IDs. For each `budget_owner_id` that carries an anonymous contribution, the assessment applies when an anonymous product contribution of ours remains on that owner. Such a contribution is a non-health product caller of this source class, or an independently scoped product contribution outside it (`other_in_scope_product_manifest_caller_ids` in the independent context). When the assessment applies, `included_manifest_caller_ids` holds every contribution on that owner except an independently eligible health caller: each product contribution, the health caller when it is not eligible, and every retained unbounded shared-IP background row on that owner. When no product contribution remains on any owner, it is empty and the decision is `no_anonymous_product_caller`. Sort it by UTF-8 bytes. A fixture that intends a separate budget gives that contribution a different `budget_owner_id` with its own evidence; different machines alone never prove one.

In `health-only-other-product-unknown`, `manifest-health`, `manifest-shared-background` and `manifest-other-product` share `anonymous-source/fixture-shared-egress`. The eligible health caller stays excluded. The out-of-class product contribution restores the assessment for that owner, so it includes `manifest-other-product` and `manifest-shared-background`. The decision is `incomplete` because that product contribution is unknown, and the background stays unbounded.

### Retained semantic controls

All IDs in this table start with `c42-health-semantic-`. Every row uses operation `sole_health_receipt`.

| ID suffix | Pre-credit source classification | Wrapper outcome | Scope1 decision | Exact private codes in full result |
| --- | --- | --- | --- | --- |
| `health-only-known` | `excluded` | `incomplete` | `no_anonymous_product_caller` | `not_captured` |
| `health-only-unknown` | `excluded` | `incomplete` | `no_anonymous_product_caller` | `not_captured` |
| `same-machine-product-known` | `combined` | `incomplete` | `incomplete` | `not_captured` |
| `same-machine-product-unknown` | `combined` | `incomplete` | `incomplete` | `not_captured` |
| `missing-machine` | `unknown` | `incomplete` | `undetermined` | `machine_unknown`, `not_captured` |
| `missing-census` | `unknown` | `incomplete` | `undetermined` | `not_captured`, `source_missing` |
| `health-only-other-product-unknown` | `excluded` | `incomplete` | `incomplete` | `not_captured` |
| `omitted-fallback-obligation` | `combined` | `incomplete` | `incomplete` | `census_unclosed`, `not_captured` |
| `unmatched-trace-request` | `unknown` | `reject` | `undetermined` | `not_captured`, `trace_conflict` |
| `model-unchanged` | `excluded_model_derived` | `incomplete` | `no_anonymous_product_caller` | `source_result_invalid` |
| `model-changed-workflow-source` | `unknown` | `incomplete` | `undetermined` | `source_result_invalid`, `workflow_source_changed` |
| `model-changed-effective-inputs` | `unknown` | `incomplete` | `undetermined` | `authentication_paths_changed`, `effective_inputs_changed`, `source_result_invalid` |
| `model-changed-matrix` | `unknown` | `incomplete` | `undetermined` | `matrix_changed`, `source_result_invalid` |
| `model-changed-dependency-closure` | `unknown` | `incomplete` | `undetermined` | `authentication_paths_changed`, `dependency_closure_changed`, `source_result_invalid` |
| `model-changed-runner-build` | `unknown` | `incomplete` | `undetermined` | `runner_build_changed`, `source_result_invalid` |
| `model-changed-authentication-path` | `unknown` | `incomplete` | `undetermined` | `authentication_paths_changed`, `effective_inputs_changed`, `source_result_invalid` |
| `model-cheaper-source-selection` | `unknown` | `reject` | `undetermined` | `source_result_invalid`, `source_selection_invalid` |
| `model-missing-source-copy-relation` | `unknown` | `incomplete` | `undetermined` | `source_copy_relation_missing`, `source_result_invalid` |
| `model-other-anonymous-step-caller` | `combined` | `incomplete` | `incomplete` | `authentication_paths_changed`, `other_anonymous_step_caller`, `source_result_invalid` |
| `model-unknown-source-health-count` | `excluded_model_derived` | `incomplete` | `no_anonymous_product_caller` | `source_result_invalid` |
| `model-certificate-transfer` | `unknown` | `reject` | `undetermined` | `source_binding_rewritten`, `source_result_invalid` |

The fallback case binds its `census_unclosed` reason to `caller-step-fallback`, which the retained census and caller-classification documents name. Its `obligation_id` is null: no retained census, classification, source or context document names the omitted obligation, and the candidate proof's own gap row cannot establish that identity. The unmatched-trace reason uses null IDs. Whole-proof `not_captured`, missing-machine, and missing-census reasons use null IDs.

The manifest is `health-format-cases.json`. It retains every earlier row and appends the semantic wrappers, source-file digests, and virtual mappings. New files are under `cases/health-format/semantic/`. The fallback and unmatched-trace controls reuse earlier concrete input bytes. Model selection, mapping, original certificate, recorder UUID binding, and source observations also reuse retained bytes.

These files define known answers only. They do not claim an implemented executor, a schema-validation run, semantic execution, capture, live provenance, egress identity, allowance, service credit, or runtime pass. A future executor must reconstruct the facts before it compares these answers.
