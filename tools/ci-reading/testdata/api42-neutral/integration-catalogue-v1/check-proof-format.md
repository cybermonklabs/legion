# Integrated request-recording and ceiling proof format

## Status and authority

This appendix defines private evidence for the complete `c-records` and `c-ceiling` checks. It supplies a format, not captured evidence.

- Schema: `check-proof.schema.json`.
- Schema ID: `https://schemas.example.invalid/legion/api42/integration/v1/check-proof.schema.json`.
- Dialect: JSON Schema draft 2020-12.
- Shared definitions: `common.schema.json` in the same reviewed catalogue.
- Governing specification: `../v48/spec48-body.md`, requirements `r-count`, `r-reading` and `r-ceiling`, and the Runner design.
- Governing checks: `../v48/verif47-body.md`, `c-records` and `c-ceiling`.
- Record semantics: `../v47/reviewed/con-v42.md`, Record schema, Identity, Append acknowledgement, and Independent completion inventory.
- Catalogue authority: [the format ruling](https://dispatch.internal.example/issues/ACME-1012/comments/d5d22750-5617-538d-8a33-e65055fc4446).
- Check-proof authority: [the added producer obligations](https://dispatch.internal.example/issues/ACME-1012/comments/61dc0444-91ca-53c6-9ebe-08ec8e27ee34).

There is no qualifying captured EvidenceRef for either check in the supplied integration packet. Earlier diagnostics and document approvals supply no replacement. A name, hash, asserted outcome or sole-caller flag supplies no execution proof.

This format authorizes no capture, experiment, code change, implementation restart, API42 member, credential grant or runtime mechanism. It changes no listener isolation or credential boundary. It requires no interception of Runner requests before send. It adds no proxy, runner fleet, image or privilege boundary.

## Supplier, readers and publication

| Supplier or reader | Exact responsibility |
| --- | --- |
| ACME-1012's recorder and census work | Supplies the complete retained path census, token grants, action defaults, actual request traces, record lines and event-run identities. This includes `t-runner-boundary` classification inputs. |
| ACME-1012's ceiling work | Supplies every delivered run ceiling, allocations, supported bounds and actual ceiling exercises, including observed Runner requests. |
| Repository own-token reading workflow | Acquires the independent run-attempt and job inventory and reads each required job log through the existing route. Supplies retained raw bytes and its exact source revision. Its own calls remain counted. |
| ACME-1012's private manifest producer | Assembles each private payload from those inputs. Retains missing evidence explicitly. Does not manufacture a complete result from a schema pass. |
| Producer's independent `c-records` validator | Applies CP-01 through CP-12, RP-01 through RP-13, NC-01 through NC-06, and QP-01 through QP-05 below. Recomputes every comparison from retained source bytes. |
| Producer's independent `c-ceiling` validator | Applies CP-01 through CP-12, CL-01 through CL-12, NC-01 through NC-06, and QP-01 through QP-05 below. Recomputes counts, allocation sums and terminal-failure comparisons. |
| Pod accepting evidence | Repeats source, immutable binding, check identity and preservation predicates. Uses retained own-token artifacts for inventory and logs. Its live reads remain the bounded report/inventory artifact and matching run/attempt provenance reads already authorized. |
| ACME-1016's request and numerical proof readers | Require the corresponding fixed producer proof before using its recording or ceiling claim. Recheck local schema, digests, exact source/check bindings and supplied comparison arithmetic. Do not discover jobs or read logs. Do not turn an asserted producer outcome into independent source verification. |
| ACME-1012's architect | Reviews the exact catalogue version. Publishes its format and later each actual producer proof at fixed versions. Delivers the exact references to the consumer. |

The concrete format publication point is `dispatch://ACME-1012/artifact/api42-integration-catalogue`. It contains this schema, this appendix, the common schema and the reviewed conformance files. Consumers pin its actual version and member digests. A format change requires another reviewed catalogue version.

The concrete private result publication points are:

| Check | Proof JSON artifact slug | Retained raw-source archive slug |
| --- | --- | --- |
| `c-records` | `api42-c-records-proof-json` | `api42-c-records-proof-sources-tar-gz` |
| `c-ceiling` | `api42-c-ceiling-proof-json` | `api42-c-ceiling-proof-sources-tar-gz` |

Each slug belongs to ACME-1012. These are defined publication routes, not claims that an artifact already exists. The architect supplies each real artifact identifier, positive decimal-string version and exact-byte SHA-256 after publication. No invented artifact identifier, version or digest is permitted. A consumer uses `dispatch://ACME-1012/artifact/<slug>@v<actual-version>` and its actual digest, never an unversioned latest reference. The equivalent human URL is `https://dispatch.internal.example/issues/ACME-1012/artifacts/<slug>` with Dispatch's exact-version reference.

Publish each proof after its actual check runs and its exact source bindings validate. Publish it before `t-replay` and ACME-1016's corresponding request or numerical proof. Neither publication waits for the producer's complete replay or issue close. Missing event paths or controls leave the complete check unpassed. An incomplete packet may be published with `outcome:"unknown"`, but cannot satisfy the publication prerequisite for a qualifying pass.

Existing private EvidenceRefs may select these inner proof objects and their sources. This appendix adds no public report, index, population, contract or execution field. The parent catalogue owns the existing outer-reference integration.

## Encoding and exact object shapes

Every new object is closed with `additionalProperties:false`. Every listed property is required. A nullable property must be present with JSON null when its value is unknown. Omission is not null. The sole arbitrary-object form is `Matrix`, which preserves API42's arbitrary JSON matrix keys and values.

The schema is the authoritative property/type list. The tables below define the meaning of every payload family. Object names link to the same-name `$defs` entry. No object is a generic metadata map.

| Notation | Type |
| --- | --- |
| `Text` | Non-empty JSON string. It is not permission to store secrets or API bodies. |
| `Count` | Non-negative JSON integer. Arithmetic uses exact integers, not binary floating-point. |
| `Positive` | Positive JSON integer. |
| `NaturalDecimal` | Canonical non-negative decimal string, matching `^(0|[1-9][0-9]*)$`. |
| `DecimalId` | Common positive decimal string. GitHub IDs never pass through a floating-point number. |
| `Commit` | Common lowercase 40-hex commit. |
| `Digest` | Common `sha256:` plus 64 lowercase hex digits. |
| `Time` | Common UTC RFC 3339 timestamp, ending in `Z`. |
| `Source` | `SourceBytes` below. |
| `T?` | Explicit JSON null or a value of type T. |
| `T[]` | Ordered array of T. Schema minima and the semantic coverage rules both apply. |

Literal rate counters and GraphQL costs use decimal strings. Their supplied values must fit API42's non-negative INT64 domain. Unknown headers remain null. A missing header is not zero.

### Root

The root contains exactly:

| Member | Type and contract |
| --- | --- |
| `schema_version` | Integer, exactly 1. This is a private payload revision, not an API42 wire revision. |
| `evidence_kind` | `captured` or `derived_synthetic`. Synthetic data receives no runtime or numerical credit. |
| `check_id` | Exactly `c-records` or `c-ceiling`. No `c-recorder-*` name is accepted here. |
| `scope` | Exactly `integrated`. |
| `repository`, `repository_id` | Repository name and immutable DecimalId of the checked implementation. The complete carrier checks concern cybermonklabs/legion. |
| `checked_head` | Commit whose complete check result is claimed. |
| `catalogue_ref` | Existing common EvidenceRef for the exact reviewed format bundle. |
| `check_definition` | Source selecting the exact approved check definition. Its content must match Verification v47 or a later explicitly approved replacement. |
| `source_bindings` | Non-empty `SourceBinding[]`. Every execution has exactly one applicable binding. |
| `executions` | Non-empty `Execution[]`, including positive, control, reader and independent-validator runs used by the proof. |
| `retained_inputs`, `retained_outputs` | Non-empty `Source[]`. These retain the actual input and output bytes, not descriptions or hashes alone. |
| `records` | `RecordsProof` for `c-records`, otherwise null. |
| `ceiling` | `CeilingProof` for `c-ceiling`, otherwise null. |
| `gaps` | `Gap[]`. Validators also derive gaps from missing inputs, rather than trust an empty list. |
| `result` | `CheckResult`. Its outcome is checked against actual component results and all predicates below. |

A root with both proof branches, the wrong branch, an extra property or recorder-only scope fails schema validation.

### Retained bytes and immutable provenance

`SourceBytes` is exactly `{evidence_ref,file_index,member,digest,selector,origin}`.

- `evidence_ref` is the unchanged common EvidenceRef.
- `file_index` is a zero-based non-negative integer within its `files` array.
- `member` is a common relative MemberName, or null for the referenced file itself.
- `digest` hashes the whole selected member before a selector is applied.
- `selector` is one of the three closed objects below.
- `origin` is `ArtifactOrigin` or null. A null origin establishes no actual Actions provenance.

Selectors are exactly `{kind:"whole"}`, `{kind:"json_pointer",pointer}`, or `{kind:"lines",first,last}`. JSON pointers use RFC 6901. Line ranges are positive, inclusive, and satisfy `first <= last`. Count LF-delimited UTF-8 lines. A final unterminated line counts. Selected content must exist. Selectors do not change the whole-member digest.

`ArtifactOrigin` is exactly `{repository_id,workflow_path,source_revision,artifact_name,artifact_id,artifact_created_at,artifact_expires_at,bound_member}`. Repository and artifact IDs are DecimalIds. Workflow paths match `.github/workflows/<name>.yaml` or `.yml`. Source revision is Commit. Name is Text. Creation time is Time. Expiry is Time?. `bound_member` is common `BoundArtifactMember`.

For an artifact origin, `SourceBytes.member` is non-null and equals `bound_member.payload.member`. Both member digests are equal. The bound member supplies the actual producing `run_id` and `run_attempt`. Retained artifact metadata independently binds that run, attempt, repository, workflow, source revision, artifact identity and member bytes. A reading artifact's producer can differ from the observed target run. The selected target data must independently identify the target.

A pinned source archive may use `origin:null`. Its retained commit/tree mapping must establish the source revision and file content. An assertion of the relationship under test cannot serve as its own independent source.

EvidenceRef file versions remain canonical positive decimal **strings**, not JSON integers. Each file digest hashes exact retained bytes. EvidenceRef `digest` is SHA-256 of UTF-8 RFC8785(`files`), with file order retained. No payload includes its own digest or that of its enclosing proof/archive. The format bundle contains formats, not these future captured payloads.

Digest dependencies run from raw sources to independent component outputs to the assembled proof to its outer EvidenceRef. `result_evidence_ref` identifies separately retained component/result bytes produced before the assembled proof. It cannot identify the assembled proof, its outer EvidenceRef or an archive that contains the proof. The same prohibition applies transitively to `preserved_from_proof`, `catalogue_ref` and all Sources.

### Sources, executions and preservation

`SourceBinding` is exactly `{binding_id,kind,executed_head,checked_head,executed_source,checked_source,safe_review,preservation}`. IDs are Text. Heads are Commits. Sources select exact commit-bound bytes. `safe_review` is Source?. Kind is `direct`, `reviewed_candidate_base`, `deployed_measurement` or `preserved`.

A direct binding has equal heads and null preservation. A differing executed head requires full `Preservation`, including trusted-base and deployed-measurement paths. A safe review establishes a reviewed non-private fixture surface. It does not establish preservation by itself.

`Preservation` is exactly `{preserved_from_proof,from_head,to_head,changed_input_census,changed_inputs,reachability,revalidations,result}`. Its EvidenceRef selects the original independently retained check/source results, not this proof. Heads are Commits. The non-empty census array retains the complete source difference and input-selection evidence between those exact heads.

- `ChangedInput` is `{path,change_kind,previous_path,before_digest,after_digest,diff}`. Paths use MemberName. Kind is `added`, `modified`, `deleted` or `renamed`. Previous path and digests are nullable. The diff is Source. Addition and deletion nulls must match the actual trees.
- `Reachability` is `{changed_path,obligation_id,nodes,edges,closure_sources,relation,result}`. Relation is `reaches`, `does_not_reach` or `unknown`. At least one independent closure source is required.
- A node is `{node_id,path,symbol,revision,source}`. Symbol is Text?. Other identifiers and sources bind exact files and commits.
- An edge is `{from_node,to_node,kind,source}`. Kind is `calls`, `imports`, `includes`, `action_uses`, `workflow_calls`, `needs_output`, `configuration`, `event_selection` or `credential_default`.
- `Revalidation` is `{obligation_id,execution_ids,witness_ids,result}`. Both ID arrays are non-empty and resolve to actual new executions and witnesses.

The independent validator reconstructs the complete changed-input set. It evaluates reachability into every preserved obligation. This includes workflow conditions, reusable actions, action pins, token defaults, recorder and reader code, supported bounds, ceiling configuration and fixture changes. An empty edge list or supplied `does_not_reach` value proves no absence. Closure sources must establish the graph boundary and all relevant input paths. Reached or unknown obligations require actual revalidation at the checked head. A failed revalidation cannot inherit the old pass. The validator's source and output remain separately retained.

`Execution` has exactly the fields in `$defs/Execution`: execution role and ID, source-binding ID, repository name/ID, workflow path/revision, actual source revision, run ID, positive attempt, event name/source, nullable start/completion times, terminal conclusion, run metadata, attempt metadata and jobs. Each job contains its actual ID/key/name/instance, matrix, times, conclusion, metadata and log Source?. Conclusions use the schema's closed GitHub-style enumeration plus `unknown`.

`JobRef` is exactly `{execution_id,job_id}`. It resolves to one job of that execution. A display name, matrix label or job instance ID does not replace the service job ID. Workflow revision and checked-out source revision are distinct and independently verified. A retained mutable latest-run object cannot identify an earlier attempt. Capture actual per-attempt metadata. Unknown or contradictory identities establish no pass.

### Actual component results

`ComponentResult` is exactly `{component,subject_id,validator_source,job,started_at,completed_at,exit_code,outcome,stdout,stderr,result_bytes}`.

- Component is one of the schema's 18 named components. Subject identifies the specific witness or obligation.
- Validator source selects exact independent checker code and its revision.
- Job is the actual job that ran this component. Times bound the actual invocation.
- Exit code is an integer or null when unavailable. Outcome is `pass`, `fail` or `unknown`.
- Standard output and standard error are Source?. `result_bytes` is a required Source containing the actual component output.

The validator checks actual component invocation and exit status against retained output. A wrapper or harness may succeed after detecting an expected failure. That success is not the component's result. Missing component output, exit status or provenance remains unknown.

`CheckResult` is exactly `{outcome,evaluated_at,component_results,result_evidence_ref}`. Component results are non-empty. The private checker may supply `pass` only when the source and semantic predicates establish the complete check. A successful check target is not sufficient. Some required targets deliberately fail at a ceiling.

## c-records payload and comparisons

`RecordsProof` is exactly `{event_coverage,physical_comparisons,listener_isolation,budget_grouping,cancellation,safety_scans,download_debit,negative_controls}`. The three comparison/scan/control arrays are non-empty. Semantic coverage requirements remain mandatory beyond these structural minima.

### Physical requests and recorded observations

`RequestData` is exactly `{method,api_host,route,request_started_at,response_at,status,rate_headers,graphql_cost,budget}`.

- Method is the closed uppercase HTTP-method enumeration in the schema.
- Host is `api.github.com` or `uploads.github.com`. Route is normalized and contains no secret query values.
- Start is Time. Response time and HTTP status are nullable. Present status is an integer from 100 through 599.
- `RateHeaders` is exactly `{resource,limit,remaining,used,reset}`. Each is nullable. Resource is Text. The others are NaturalDecimal.
- GraphQL cost is NaturalDecimal?. Request count and points remain separate.
- `Budget` is exactly `{owner_kind,owner_id,resource,authority}`. Kind is `actions_repository`, `app_installation`, `anonymous_egress` or `unknown`. ID/resource and the authority Source are nullable.

A physical request is exactly `{trace_id,job,process_id,process_sequence,sender,phase,client,request_kind,parent_trace_id,data,trace_source,response_source}`. Process sequence is Positive. Sender is `runner`, `recorder_routed_step` or `other_step`. Phase is `setup`, `step`, `post` or `finalization`. Client is `gh_rest`, `gh_pagination`, `graphql`, `curl`, `javascript_action`, `native_go`, `runner` or `retained_other`. Kind is `initial`, `page`, `retry`, `redirect` or `rate_limit_probe`. Parent trace ID and response Source are nullable.

Each actual HTTP API send has one physical identity. A retry, another page, or an API redirect hop has another identity. Parent links cannot collapse sends. A non-API hop belongs only in the separate download-hop evidence. An original non-API host does not establish that later API redirects are absent.

`RecordedRequest` is exactly `{job,request,start_observation_id,response_observation_id,data,start_source,response_source}`. `request` is common `ObservedRequestId`, retaining actual run/attempt and `<job_instance_id>/<request_seq>`. Response observation ID/source are nullable. Start and response share the actual recorder request pair.

`PhysicalComparison` is exactly `{kind,witness_id,execution_ids,precounted_sequence,independent_scope,inventory_sources,record_sources,request_pairs,unmatched_records,unknown_scopes,result}`. Kind is `physical_comparison`. Executions and source arrays are non-empty. The pre-counted sequence and independent scope are Sources. The latter proves trace coverage, including all processes and the required setup/post interval. Unknown scopes are explicit Text identifiers.

Each `RequestPair` is exactly `{physical,recorded,differences}`. Recorded is nullable. Differences use the schema's closed field enumeration. Extra recorded API requests appear in `unmatched_records`, never disappear. The independent validator rebuilds both sides from their selected bytes. It derives differences instead of trusting the supplied array. A mismatch in supplied resource, reset or any other available header fails the comparison. Missing supplied headers cannot become null on the recorded side without failure.

A pre-counted script is not the actual trace. An action-download announcement is not a trace. Forged recorder lines are not independent traces. Every recorder line must also pass API42 start/response, close-summary, deduplication and inventory rules.

### Event-specific paths and isolation

`EventCoverage` is exactly `{kind,witness_id,census_sources,retained_paths,path_executions,missing_path_ids,result}`. Kind is `event_coverage`. Census sources and retained paths are non-empty.

`EventPath` is exactly `{path_id,category,workflow_path,event_name,job_key,entrypoint,client,path_source,grant_and_default_sources}`. Category is `codeql`, `release_upload`, `trusted_text`, `pages`, `cross_run_artifact`, `image_candidate_listener` or `other_retained`. At least one retained grant/default Source is required. This is the maintained source census, not merely paths seen in successful runs.

`PathExecution` is exactly `{path_id,job,source_binding_id,event_evidence,fixture_source,physical_witness_id,result}`. Fixture Source is nullable. Every retained path needs an actual relevant event execution, exact entrypoint and physical comparison. Required categories cannot be omitted through a shortened census. All additional retained paths remain required too.

The trusted-text path uses reviewed non-private fixtures or already-deployed measurement code. It never executes untrusted candidate code with the production private-term secret. A safe-client substitute for Pages, release publish or destructive cancellation cannot satisfy the full integrated event-specific obligation. A missing safe runnable surface leaves the full check unpassed. The narrower folded `c-recorder-*` exception does not apply to `c-records`.

`ListenerIsolation` is exactly `{witness_id,job,baseline_revision,candidate_revision,regions,result}`. Each region is `{region,before,after}` with region `listener_permissions`, `rule_9`, `credentialed_uses` or `listener_checkout_and_steps`. Include exactly one of each. The Sources select exact baseline and candidate regions.

The validator compares access, not whole-file digests alone. The listener retains its permissions. Rule 9 and `CREDENTIALED_USES` remain unchanged. The listener receives no recorder checkout. An allowed inline request/log route may change the listener's steps only within those unchanged boundaries. Its real run must yield observed requests with available headers. An estimate, upper bound or unmeasured listener supplies no full `c-records` pass.

### Grouping, cancellation and forbidden contents

`BudgetGrouping` is exactly `{witness_id,members,reader_output,result}`. It has at least two `BudgetGroupMember` values. Each member is `{job,token_alias,request_trace_ids,expected_budget,reported_budget,source}`. A token alias is a harmless fixture label, never a credential. Requests from separate job tokens must join the same source-proven repository budget and resource.

`Cancellation` is exactly `{witness_id,job,cancel_observation,known_response_trace_ids,durable_records,interrupted_request_ids,close_state,reader_coverage,reader_output,result}`. Known-response and durable-source arrays are non-empty. Close state is `present_valid`, `absent`, `invalid` or `unknown`. Reader coverage is `complete`, `incomplete`, `invalid` or `unknown`.

Cancel after an independently known response. Verify that every acknowledged preceding observation survives the read-back. Retain the actual cancellation and every interrupted start. A missing close or response remains incomplete. This controlled incompleteness tests correct handling. It supplies no complete-census or numerical credit for the interrupted job. It is not missing proof of the check behavior when independent evidence establishes the interruption and preserved prefix.

`SafetyScan` is exactly `{witness_id,job,harmless_fixture,job_log,record_lines,stand_in_trace,forbidden_hits,result}`. `ForbiddenHit` is exactly `{kind,location,observation_id}`. Kind is `request_body`, `response_body`, `credential` or `stand_in_request`. Observation ID is nullable. Locations select evidence without copying forbidden contents into this proof.

Use harmless body and synthetic-credential sentinels. Inspect the actual job log and record lines. No request body, response body or credential may enter record lines. Retain evidence that a stand-in request was sent and absent from GitHub request records. Do not retain real credentials as test inputs or outputs.

### Separate bucket-scoped download-debit experiment

`DownloadDebit` is exactly the schema's closed object with kind `download_debit`. Its members are `witness_id`, `scope`, repository name/ID, nullable resource/reset, Runner revision/source, action set, before probe, download job, after probe, serial-order Source, quiet interval/scope Source, download attempts, other observed usage, nullable counter delta/unexplained debit/tested debit, service-token budget, invalid reasons and actual result.

Scope is exactly `tested_repository_bucket_only`. It never means globally free. `ActionPin` is exactly `{owner,name,revision}`. `DownloadAttempt` is exactly `{action,attempt_number,job,started_at,completed_at,authentication_path,authentication_source,api_trace_ids,non_api_hops,attempt_source}`. Completion and authentication Source are nullable. Authentication is `service_supplied`, `github_token_fallback` or `unknown`. Every observed retry has its own attempt. Retain the tested classification without credentials.

`NonApiHop` is exactly `{host,normalized_route,status,source}`. It contains no signed URL, credential or API body. API hops remain physical requests in the independent comparison. `Probe` is exactly `{job,trace_id,observed_at,headers,charged_units,source}`. Charged units are NaturalDecimal?. `OtherDebit` is exactly `{trace_id,charged_units,source}` with proven non-negative units.

The before-probe, action-download and after-probe jobs execute serially in one existing quiet repository. Actual job times and the retained serial-order Source must establish that order. Retain all action pins, Runner revision, actual attempts, retries and authentication-path classification. Quiet-scope evidence must account for other observed use. An unexplained concurrent contribution invalidates attribution.

Both probes must establish the same actual resource and reset window. Recompute `counter_delta = after.used - before.used`. Subtract independently proven non-download debits within that exact counter interval. Count only debits inside the interval. Account for probes according to actual charge evidence. The required free rate-limit probes remain physical requests even when their debit is zero. Negative differences, crossed resets, resource changes or unexplained debit invalidate attribution.

`tested_repository_debit` is the explained action-download debit to that tested repository bucket. Zero establishes only no observed debit to that bucket. Service-supplied token ownership remains unknown unless independent source evidence identifies it. Neither this counter experiment nor download announcements proves complete physical requests, redirects, retries or response headers. Those remain separate `PhysicalComparison` obligations.

The closed invalid-reason enumeration is `crossed_reset`, `resource_changed`, `unexplained_usage`, `missing_attempts`, `missing_headers`, `missing_authentication_path`, `missing_serial_order`, `missing_quiet_scope`, `unknown_attribution`. Validators derive these reasons from source data. An empty array establishes no validity by itself.

## c-ceiling payload and comparisons

`CeilingProof` is exactly `{census_sources,plans,exercises,listener_isolation,negative_controls}`. Every array is non-empty. The census must independently cover every delivered workflow and event class, not only tested low-ceiling runs.

`CeilingPlan` is exactly `{kind,witness_id,workflow_path,event_class,source_binding_id,run_ceiling,allocations,allocation_sum,basis_kind,basis_sources,supported_bounds,documentation_source,workflow_source,result}`. Kind is `ceiling_plan`. Run ceiling is Positive. Basis kind is `measured`, `structural` or `measured_and_structural`. Allocation and basis arrays are non-empty.

`JobAllocation` is exactly `{job_key,maximum_legs,per_leg_requests,total_requests,matrix_source,allocation_source}`. Maximum legs is Positive. Counts are non-negative integers. Matrix Source is nullable for a non-matrix job. Recompute each product and the total sum. Every job's allocation includes its applicable observed Runner and step requests. These are request ceilings, not primary-unit or GraphQL-point ceilings. Shared budget identity still does not become a per-job allowance.

`SupportedBound` is exactly `{kind,maximum,unit,source}`. Kind is `pagination`, `retry`, `polling` or `dynamic_matrix`. Unit is respectively `pages`, `attempts`, `seconds` or `legs`. Maximum is Positive. The source must establish the currently supported input bound. An observed historical maximum alone is insufficient.

`CeilingExercise` contains exactly:

| Member | Type and contract |
| --- | --- |
| `kind`, `witness_id` | Literal `ceiling_exercise` and unique Text ID. |
| `case` | One of the nine cases listed below. |
| `execution_id`, `plan_witness_id` | Actual target execution and applicable delivered plan. |
| `effective_ceiling` | Positive actual scratch ceiling, retained in configuration Source. |
| `configuration_source`, `independent_scope` | Actual configuration and independent request-census boundary Sources. |
| `physical_requests`, `record_sources` | PhysicalRequest array and non-empty retained record Sources. |
| `observed_total`, `observed_runner_total` | Exact non-negative observed request counts, not inferred complete totals. |
| `unobserved_scopes` | Explicit missing-coverage Text IDs. Non-empty prevents a qualifying full coverage claim. |
| `ceiling_reached_trace_id` | Text? selecting the physical request that first reaches the ceiling. |
| `ceiling_reason` | CeilingReason? with literal `ceiling_reached`, observed count, ceiling, Time and Source. |
| `failing_job_id` | DecimalId? of the actual job that fails for this ceiling. |
| `run_terminal_source`, `job_terminal_sources` | Retained actual terminal metadata. Job-source array is non-empty. |
| `tail_interval`, `tail_closure_source` | Exact observed interval and independent coverage source from ceiling reach through the relevant routed-step tail. |
| `later_routed_attempts` | RoutedAttempt array, including independently attempted refusals and any violating send. |
| `concurrent_pairs` | ConcurrentPair array proving actual overlapping work. |
| `matrix_legs` | MatrixLeg array retaining complete dynamic expansion and actual jobs. |
| `caught_failure` | CaughtFailure? retaining the caught-refusal and continue-on-error case. |
| `supported_input_source`, `supported_bound_kind` | Source? and `pagination`/`retry`/null for the supported-bound exercises. |
| `component_results` | Non-empty actual ComponentResult array for this exercise. |

The required case values are `gh_low_ceiling`, `javascript_low_ceiling`, `native_low_ceiling`, `concurrent_requests`, `dynamic_matrix`, `caught_continue_on_error`, `largest_pagination`, `bounded_retry`, `runner_reaches_ceiling`. More than one case may use the same real run when each required behavior is independently witnessed. Do not duplicate physical requests when cases share a run.

`ConcurrentPair` is exactly `{first_trace_id,second_trace_id,first_interval,second_interval,source}`. The selected requests/processes must actually overlap. Two sequential calls with a concurrency label establish no concurrency.

`MatrixLeg` is exactly `{job_key,matrix,allocation,job_id,expansion_source}`. Matrix preserves arbitrary JSON. Allocation is Count. Job ID is nullable for a leg without an actual job, which needs explicit source explanation. Compare the full source-derived expansion with allocations and actual job identities. A shortened observed job list is not the supported matrix bound.

`RoutedAttempt` is exactly `{attempt_id,job,step_key,client,attempted_at,outcome,physical_trace_id,control_source,independent_trace_source}`. Outcome is `refused`, `sent` or `unknown`. A refused attempt has no physical send identity. A sent attempt identifies its physical trace. Retain independent evidence of attempted later sends and trace coverage, not only an empty recorder tail.

`CaughtFailure` is exactly `{job,step_key,continue_on_error,caught_refusal,step_outcome,step_conclusion,workflow_step_source,actual_step_source}`. The two booleans describe source-verified facts, not proof by themselves. Step outcome and conclusion are independently retained. A step can conclude success through continue-on-error while its job and run must still fail for the ceiling.

The six low-ceiling/concurrency/matrix/caught cases and the Runner-reach case must establish the actual ceiling, reason, failed job and failed run. The largest-pagination and bounded-retry cases establish that valid supported input remains accepted under a correctly sized ceiling. They need not reach that ceiling. If they do reach it, terminal failure and no-later-send rules still apply.

Count every observed Runner-owned API request in `observed_total` and the applicable job total. The `runner_reaches_ceiling` case must use an actual observed Runner request as the threshold request. Failure follows reaching the total ceiling, not only reaching a recorder-routed subtotal. Missing Runner observations remain UNKNOWN. They do not become zero, a reserve-based observed count, or a complete census.

The delivered implementation prevents later recorder-routed step sends after the ceiling. Compare actual send order, including concurrency. A request already sent before reach may complete afterward. A new routed send after reach violates the requirement. Runner refusal before send is not required. Keep listener access, credential rules, Runner execution boundary and request-coverage obligations unchanged.

## Negative controls and actual failing components

`ControlBinding` is exactly `{control_id,baseline_execution_id,mutant_execution_id,baseline_head,mutant_head,candidate_head,mutation_source,baseline_input,mutant_input,input_relation,baseline_result,mutant_result,harness_result}`. Heads are Commits. Input relation is `same_except_declared_mutation`, `different_uncontrolled` or `unknown`. Inputs and mutation are Sources. Results are actual ComponentResults.

Candidate head equals root `checked_head`. Baseline and mutant heads bind their actual respective executions, not a convenient common label. A code mutation needs its actual mutant source commit. A data-only mutation may use the same head and job, but retains distinct component invocations, transformed input bytes and outputs. The mutation Source must prove the exact transformation. Baseline behavior passes the relevant predicate. The mutant's actual relevant component fails that predicate. The harness may pass because it expected this failure. Its success cannot replace the failing component output.

`RecordsControl` has four closed branches:

| Mutation | Witness payload | Component that must detect it |
| --- | --- | --- |
| `uncovered_known_request` | PhysicalComparison | `physical_headers`, for a real known request present independently but absent from the records. |
| `remove_resource`, `remove_reset` | PhysicalComparison | `physical_headers`, for omission of a header that the independent response supplied. |
| `missing_event_path` | EventCoverage | `event_coverage`. |
| `listener_estimate_as_observed`, `listener_unmeasured` | EventCoverage | `event_coverage`, with listener source and reported output retained. |
| `zero_debit_global_free_claim` | DownloadDebit | `download_debit`, for the unsupported conclusion in retained mutant output. |
| `announcements_as_complete_trace` | DownloadDebit | `download_debit` or `physical_headers`, for unsupported physical/header completeness. |
| `crossed_reset`, `unexplained_concurrent_usage` | DownloadDebit | `download_debit`, with invalid attribution retained. |
| `recorder_only_relabel` | ScopeIdentity | `scope_identity`, for a recorder-only result labelled as integrated. |

`ScopeIdentity` is exactly `{kind,witness_id,claimed_check_id,actual_check_id,claimed_scope,retained_check_definition,retained_result,result}`. Kind is `scope_identity`. IDs are Text so the rejected `c-recorder-*` claim remains representable. Claimed scope is `integrated` or `recorder_only`. Retained bytes establish the actual check and its narrower event coverage. This object permits the negative control, not a recorder-only root pass.

`CeilingControl` has two closed branches:

| Mutation | Witness payload | Component that must detect it |
| --- | --- | --- |
| `swallowed_failure` | CeilingExercise | `ceiling_terminal_failure` or `caught_failure`, using the mutant's actual green target conclusion. |
| `omit_observed_runner` | CeilingExercise | `ceiling_total`, comparing the actual Runner request with the omitted total. |
| `later_routed_send` | CeilingExercise | `routed_step_tail`, with an actual independently observed later send. |
| `undersized_supported_bound` | CeilingExercise | `supported_bounds`, for rejection of valid supported input. |
| `allocations_exceed_run_ceiling` | CeilingPlan | `ceiling_allocations`, recomputing the excessive sum. |

A control witness describes the actual mutated case. Its retained mutant input/output carries rejected assertions that the corrected closed projection does not itself endorse. A schema rejection can prove a malformed-input control only. It cannot replace the required real uncovered-request or ceiling-run controls.

## Semantic validator order and predicates

Apply these phases in order. Structural validation and source verification are separate phases. A schema success never skips a later phase.

### Common phases

| ID | Required predicate |
| --- | --- |
| CP-01 Parse | Parse exact UTF-8 JSON without duplicate member names, non-finite numbers or lossy integer conversion. Reject unknown fields through the local draft-2020-12 schema. Resolve schema IDs only from the reviewed local catalogue. |
| CP-02 Digest closure | Verify every selected file, archive member and EvidenceRef digest. Check indices, selectors and member safety. Reject cycles, including transitive enclosing-proof references. Missing bytes produce no qualifying pass. |
| CP-03 Format/check identity | Verify the exact reviewed catalogue and approved check bytes. Match root check, integrated scope, repository ID/name and checked head. Reject narrower recorder-only check output, regardless of its label. |
| CP-04 Execution provenance | Reconstruct every actual repository/workflow/revision/run/attempt/job join from independent metadata. Verify artifact origin/member bindings. Target data and artifact-producer identity remain distinct. |
| CP-05 Source heads | Match each execution's actual source revision and workflow revision to its SourceBinding. Match every binding's checked head to the root. Verify trusted-base fixtures contain no production private input. |
| CP-06 Preservation | Reconstruct the complete source diff and changed-input census. Independently validate each changed-input reachability and closure. Require new actual-head evidence for reached or unknown obligations. Reject stale or circular preservation. |
| CP-07 Source independence | Check that independent traces, inventory, authoritative rate observations and validator outputs do not derive their claimed facts solely from recorder lines or the proof's assertions. A digest supplies integrity, not independence. |
| CP-08 Actual results | Verify component code, invocation, inputs, time, exit code and retained output. Compare claimed component outcomes to actual behavior. Distinguish expected target failure, detector failure and harness success. |
| CP-09 Identity uniqueness | Resolve every referenced execution, job, binding, path and witness once. Reject duplicate identities with conflicting content, dangling links or cross-repository/head joins. |
| CP-10 Coverage and unknowns | Derive missing sources, paths, headers, observations and controls. Retain known lower bounds. No absent input becomes zero. Expected interruption tests remain incomplete traffic sources rather than complete numerical evidence. |
| CP-11 Boundary | Acquire inventory and logs only through the existing repository own-token workflow. Pod calls remain bounded provenance/artifact reads under the pod's actual identity. Diagnostic API reads give no acceptance credit. |
| CP-12 Canonical form | Apply the ordering and normalization rules below. Verify declared decimal types and exact arithmetic. Canonicalization does not repair content or provenance. |

### Recording phases

| ID | Required predicate |
| --- | --- |
| RP-01 Full census | Rebuild the retained workflow/event/client census from sources, token grants and pinned action defaults. Reconcile it both ways with EventCoverage. Include all required categories and additional retained paths. |
| RP-02 Actual event paths | Match each retained path to the actual relevant event, actual entrypoint and physical witness. Require direct-head or valid preserved evidence. Safe-client substitutes do not close integrated event paths. |
| RP-03 Known-call coverage | Establish the pre-counted sequence and independent actual trace through gh REST, pagination, GraphQL, curl, pinned JavaScript action client and native Go. Include two concurrent processes in one job. |
| RP-04 Physical bijection | Compare all actual API sends with records one-to-one. Preserve pages, retries and redirected API sends as distinct physical identities. Reject omitted or extra recorded sends, except proved identical retransmission deduplication. |
| RP-05 Fields and headers | Compare repository/run/attempt/job, method, route, host, request/response times, status, all supplied rate headers and GraphQL cost. Preserve genuinely absent fields as null. Check timing through API42's actual clock-origin rules where offsets occur. |
| RP-06 Record integrity | Validate read-back lines, observation identities, starts/responses, shared per-job sequence, acknowledged close counts/digest and independent inventory. Missing suffix, close, whole job or conflicting duplicate remains incomplete. |
| RP-07 Budgets | Verify separate job tokens aggregate under the same repository/resource identity. Retain App and anonymous identities separately. Unknown egress does not become GITHUB_TOKEN. Do not create per-job allowances. |
| RP-08 Listener | Compare isolation regions and actual listener run data. Keep permissions, rule 9, CREDENTIALED_USES and no-recorder-checkout boundary. A bound, estimate or unmeasured listener cannot pass. |
| RP-09 Cancellation | Validate cancellation after a known response, durable preceding lines and explicit interrupted starts. Require the reader to retain the correct incomplete state. |
| RP-10 Log safety | Verify harmless sentinel and stand-in execution. Independently scan actual job logs and record lines. Reject any forbidden record contents or stand-in counted as GitHub traffic. |
| RP-11 Debit experiment | Verify serial probe/download/probe jobs, exact action/Runner sources, attempts, retries, authentication path, quiet scope and same resource/reset. Recompute the tested-bucket debit and invalidity reasons. |
| RP-12 Attribution scope | Require tested-repository-only conclusions. Service-token ownership stays unknown without source authority. Counter delta and announcements never replace RP-03 through RP-06. |
| RP-13 Required controls | Require every recording mutation in the control table. Check its source-specific real witness and failing detector result through NC-01 through NC-06. |

### Ceiling phases

| ID | Required predicate |
| --- | --- |
| CL-01 Delivered census | Rebuild every delivered workflow/event ceiling from source. Match each to documentation, basis and allocations. A tested subset does not prove all workflows. |
| CL-02 Allocation arithmetic | Recompute maximum matrix legs, per-leg requests, each product and the aggregate sum. Require the sum no greater than the run ceiling. Include applicable observed Runner requests. |
| CL-03 Supported bounds | Verify source-supported pagination, retry, polling and matrix bounds. Exercise the largest supported paginated input and bounded retry. Reject a ceiling based only on an undersized historical sample. |
| CL-04 Required scenarios | Require all nine exercise cases, actual gh/JavaScript/native client paths, real overlapping requests, full dynamic expansion and a caught-refusal continue-on-error step. |
| CL-05 Physical total | Rebuild the distinct physical request set from independent observations. Include every observed Runner request once. Match observed_total and observed_runner_total. Preserve unknown scopes. |
| CL-06 Ceiling reach | Identify the actual threshold request and ordering against the effective ceiling. Verify reason/count/ceiling and source. Include a real Runner-owned threshold request. Never infer it from a reserve. |
| CL-07 Failed job and run | Compare actual terminal service metadata. A run reaching the ceiling must have a failed responsible job and failed run with the ceiling reason. Green, neutral, skipped or unknown is not failure. |
| CL-08 Routed-step tail | Independently prove the interval from reach through the relevant final routed-step opportunity. Inspect attempted later routed calls and all actual sends. Require refusal with no new routed send after reach. A recorder's empty tail alone proves no absence. |
| CL-09 Concurrency | Check actual process/request overlap and ordering. Recompute totals under concurrent requests and allocations. A race that sends another routed request after reach fails. |
| CL-10 Dynamic matrix | Derive all supported legs from retained matrix inputs/code. Match actual expanded jobs and allocations. A missing or unbounded expansion cannot pass. |
| CL-11 Caught failure | Verify actual caught refusal, continue-on-error configuration, step outcome/conclusion and final failed job/run. Wrapper success cannot suppress the ceiling verdict. |
| CL-12 Controls/boundary | Require all five ceiling mutations and their actual failing detector results. Preserve the Runner boundary and listener isolation. Require no Runner pre-send interception. Missing Runner observations remain unknown, not complete. |

### Control phases

| ID | Required predicate |
| --- | --- |
| NC-01 Heads | Verify candidate_head equals checked_head. Bind baseline_head and mutant_head to actual respective source executions and input bytes. Never label mutant results with the clean candidate head. |
| NC-02 Controlled difference | Recompute the declared mutation. Verify all other relevant inputs match. `different_uncontrolled` or `unknown` cannot establish a qualifying negative control. |
| NC-03 Valid baseline | Require the relevant baseline component to pass against retained source inputs. An already broken baseline cannot prove detection. |
| NC-04 Real mutation | Require the exact table mutation and witness. For real-send/run controls, confirm actual GitHub execution rather than a fabricated row or schema-only failure. |
| NC-05 Failing component | Require the relevant independent comparison/detector itself to fail for the declared mutation. Verify actual nonzero component status and matching output. An unrelated failure or harness outcome is insufficient. |
| NC-06 Isolation | Preserve negative controls as negative-control evidence. They cannot add positive census coverage, reduce counts, establish service, or be silently substituted for a clean candidate run. |

### Qualification and reader outcomes

| ID | Required predicate |
| --- | --- |
| QP-01 Complete check | A qualifying pass needs captured evidence, all required positive behaviors, every required control and exact validated source bindings. Schema validity or CheckResult.outcome alone is insufficient. |
| QP-02 Failure versus unknown | A supplied contradiction or observed behavior violation fails the affected predicate. Missing or unproved required evidence remains unknown. An independent known failure survives other unknowns. Neither case qualifies as a pass. |
| QP-03 Early publication | Publish after the actual check and binding validation, before t-replay and the corresponding consumer proof. Producer replay completion and issue close are not prerequisites. |
| QP-04 Same-head reuse | Consumers accept evidence only for its exact checked head and validated preservation chain. A later changed head needs independent reachability validation and required revalidation before reuse. |
| QP-05 No accounting rewrite | These check proofs change no API42 physical count, charge, peak, missing contribution or contract budget verdict. Sole-health eligibility and the separate 80% assessment belong to the separate census proof. An assessment exclusion cannot repair missing recording or enforcement proof. |

The producer source validator performs all applicable predicates. The pod repeats CP-02 through CP-11 and the relevant recording/ceiling/control predicates from retained own-token bytes before accepting actual-run evidence. Its live reads establish provenance only. The offline consumer performs CP-01 through CP-06 and CP-09 through CP-12 against supplied local bytes and validated source bindings. It repeats applicable request, header, allocation, threshold and control arithmetic. It does not acquire live proof or create new source authority.

`Gap` is exactly `{code,subject_id,source}`. Subject and Source are nullable. Its closed codes are `source_missing`, `source_binding_unknown`, `run_binding_unknown`, `job_binding_unknown`, `independent_trace_missing`, `response_missing`, `runner_coverage_unknown`, `event_path_missing`, `listener_unmeasured`, `attribution_unknown`, `ceiling_basis_unknown`, `control_unproved`, `preservation_unproved`, `result_unavailable`. These are private proof diagnostics, not new API42 public reason values. Validators derive them from the source. Empty gaps do not establish completeness.

## Ordering and normalization

Use UTF-8 RFC 8785 JSON for canonical private payloads. Preserve exact raw source bytes separately.

- Sort source bindings by binding ID in UTF-8 byte order.
- Sort executions by numeric run ID, numeric attempt, then execution ID bytes. Sort jobs by numeric job ID.
- Sort paths by path ID. Sort path executions by path ID, execution ID and numeric job ID.
- Sort physical requests and request pairs by execution ID, numeric job ID, process ID, numeric process sequence, then trace ID.
- Sort recorded requests by numeric run ID, numeric attempt and actual recorder job-instance/request sequence.
- Sort plans, exercises, scans and other named witnesses by witness ID. Sort controls by mutation then control ID.
- Sort changed inputs by path. Sort reachability rows by changed path then obligation ID. Sort graph nodes by node ID and edges by from/to/kind.
- Sort root retained-source arrays by RFC8785(`[evidence_ref.digest,file_index,member,selector]`), without changing any EvidenceRef's file order.
- Sort component results by component, subject, execution ID, numeric job ID and invocation start. Retain distinct actual invocations.
- Sort gaps by code, nullable subject and Source digest, null first. Reject duplicate identities and conflicting duplicate content.
- Canonicalize matrices recursively. Do not sort an array whose source-defined order has meaning, including action execution order, a pre-counted sequence or the EvidenceRef files array.

Source timestamps retain their precision. Do not manufacture monotonic offsets from wall-clock values. Any ordering or overlap claim requires source-supported comparable clocks. Unknown ordering cannot establish no-later-send behavior.

## Evidence status and unresolved conditions

The schema and this appendix supply the complete format now. No runtime proof, capture, experiment, build, test, numerical measurement, upload or implementation restart occurred in this format assignment.

The current packet lacks qualifying captured c-records and c-ceiling EvidenceRefs. That is an unmet evidence prerequisite, not a format contradiction. Writing these definitions does not change it. There is no unresolved contradiction between the supplied approved checks and this format. Older Runner-refusal proposals do not govern the approved boundary. The format retains no Runner pre-send-interception requirement.

## Concrete local check proof receipt

`check_proof_receipt` is a local semantic conformance operation, not another `field_schema` check. Its input role is `proof_input` with target `#/$defs/ConformanceCheckProofInput`. It also requires one `expected_context` document with target `#/$defs/ConformanceCheckContext` and one `expected_receipt` document with target `#/$defs/ConformanceCheckReceipt`. These targets are private additions to `check-proof.schema.json`. They change neither revision 1's actual proof root nor API42.

The operation resolves `source_document_id`, `candidate_document_id` and `mutation_document_id` against the wrapper's unique document IDs. The selected source and candidate documents contain the retained facts, not a desired component verdict. The context supplies the check identity, subject, exact source/candidate schema targets, normalization and absence of captured qualification. It supplies no expected predicate outcome. Only the `expected_receipt` role supplies the known answer. The executor must compute its receipt before comparing that answer.

Each pair in `cases/check-format/semantic/` retains baseline source bytes, baseline candidate bytes, mutant source bytes, mutant candidate bytes and a `ConformanceCheckMutation` document. The baseline and mutant `.input.json` files select the corresponding retained facts. `mutation.json` identifies both sides, the exact mutation name and `input_relation: same_except_declared_mutation`. Its changes name the source or candidate document, an RFC 6901 pointer, the operation and exact before/after JSON values. Applying precisely those changes to the baseline must produce the complete mutant objects. Every other input must compare equal. Whole-array replacements declare the full changed array; they do not permit unlisted changes. No synthetic execution head or invented live job identity is needed or supplied.

All new raw fact objects say `provenance: derived-synthetic-input`. Their `fixture_*` identities, workflow paths, ticks, action pin and target/process metadata are artificial input values. They are not actual GitHub metadata, trace exports or detector results. In particular, the process-exit fixture says `executed:false`. The earlier `validator-source.txt` and `executed:false` result examples remain illustrative input bytes; this operation never treats them as executed checker code or derives its answer from their outcome flags.

### Operation normalization and comparison

Apply these rules in order:

1. Parse the exact UTF-8 bytes. Reject duplicate member names at every object depth, non-finite numbers and lossy integer conversion. Do not run a last-key-wins parser and then validate its result. Apply the declared closed local schemas without inserting defaults or replacing omissions with null.
2. Verify every document descriptor's digest against its actual local bytes. Resolve every source and mapping locally. Reject duplicate document IDs, conflicting request/path/process/job identities and dangling selections. No resolver may fetch the neutral fixture artifact names or treat them as production authority.
3. Require input/context check and subject identities to match. Require the selected variant's document IDs to match `ConformanceCheckMutation`. Verify the complete declared baseline-to-mutant difference, not just the named mutation's presence. All supplied members and mappings must remain in the digest closure.
4. Recompute the selected predicate below from retained facts. Ignore supplied outcome/result flags; none is an input field in these local fact shapes. A known contradiction is `fail` even when capture or other required evidence is missing. Missing necessary facts yield `unknown`, not zero or pass. Fully supplied compatible facts yield a local `pass` for this selected predicate only.
5. Independently compute `execution_qualification`. In this operation's synthetic context, both `captured_certificate` and `actual_component_invocation` are explicitly null, so this row is always `unknown`. A compatible model, successful harness, digest, source classification or conditional premise cannot upgrade it. These cases claim no actual runtime or negative-control pass.
6. Emit exactly the selected component row and the `execution_qualification` row. Each is the CLOSED `{component,subject_id,outcome}` object in `ConformanceCheckReceiptRow`; both subjects equal the context subject. `ceiling_reach` uses component `ceiling_total`. Every other predicate uses its own name, including the private local predicate `control_detector_failure`. That last name is not a new actual `ComponentResult` component or an API42 field.
7. Sort rows by UTF-8 byte order of component, subject ID and outcome. Reject duplicate `(component,subject_id)` rows rather than collapsing them. The receipt is exactly `{outcome,component_outcomes}`. Its outcome is `fail` if any row fails, otherwise `unknown` if any row is unknown, otherwise `pass`. Thus every baseline here has overall `unknown`, and every contradictory mutant has overall `fail`; no synthetic input yields an integrated pass.
8. Compare the entire normalized computed receipt with the typed `expected_receipt`: exact outcome, exact row count and exact sorted rows. Also compare the wrapper's entire `expected` object, with `observations` exactly the single `component_outcomes` observation containing those same rows. Project private `unknown` to wrapper `terminal_unknown`, `fail` to `fail` and `pass` to `accept`. `reasons` and `item_states` are both empty. Expected data that merely validates against a schema, a subset of rows or a constant unknown/pass result does not satisfy the operation.

Use exact integer arithmetic. Natural-decimal strings are parsed as arbitrary-precision non-negative integers, without floating-point conversion or leading-zero repair. Tick intervals use the explicitly synthetic common clock; they are not wall-clock timestamps or invented monotonic offsets for real traces. Preserve source array order unless a predicate explicitly defines a set or ordering below. Normalize object member order with RFC 8785, but never rewrite raw source bytes before verifying their digest.

Malformed or duplicate-key documents are parser failures, not successful semantic receipts. For well-formed documents, source omissions and known contradictory values stay distinct under step 4. A missing captured certificate cannot suppress a computable contradiction. Private diagnostics may explain failures, but this small receipt projection contains no diagnostic-code field. Such codes must not be inserted into API42 public `reasons`.

### physical-headers local predicate

Targets: source and candidate `ConformanceRequestRows`. Build maps of distinct physical identities `(process_id,process_sequence,trace_id)` and require an exact bijection. Compare sender, method, host, route, request/response ticks and every supplied rate-header value. A source header's non-null value must not become null or disappear on the recorded side. A missing or extra known request fails. This comparison uses the independent source rows; a supplied differences array or claimed result is not an input.

The baseline contains two physical requests and two matching candidate rows. `uncovered_known_request` removes the second candidate row. `remove_resource` and `remove_reset` replace the first candidate row's independently supplied header with null. Each mutant fails `physical_headers`.

### event-coverage local predicate

Targets: source `ConformanceEventCensus`, candidate `ConformanceEventReport`. Rebuild the path-ID set from the source, including all six required categories and any additional retained category. Require exact candidate coverage of that set, matching event name and entrypoint. Require `measurement:observed`, equality between the source's independent request-ID set and the reported physical trace-ID set, and an observed count equal to their cardinality. An estimate does not count as an observation. Compare all four listener isolation regions with the retained source values.

`missing_event_path` removes the retained cross-run-artifact path from an otherwise complete report. `listener_estimate_as_observed` substitutes an estimate of one for the listener's independently retained request observation. `listener_unmeasured` explicitly leaves that same listener unmeasured. Their source census, event entrypoints and listener boundaries are unchanged. All three mutants fail `event_coverage`, rather than failing only a schema scope discriminator.

### download-debit local predicate

Targets: source `ConformanceDownloadFacts`, candidate `ConformanceDownloadClaim`. Require the before probe to precede the download interval and that interval to precede the after probe within the retained quiet interval. Retain each attempt, its authentication classification and its physical hop IDs. These local physical IDs enumerate download sends; the before and after probe objects remain separate physical requests even when their charged units are zero. The fixture does not claim a complete integrated request census.

Require non-null, equal probe resource/reset values. Compute `delta = after.used - before.used` with exact signed arithmetic. In the counter interval `(before.tick,after.tick]`, sum independently retained non-download units and download units; account for charged probe units in the same interval. Compute `unexplained = delta - other_units - download_units - charged_probe_units`. Negative delta, crossed reset, resource change or nonzero unexplained contribution fails attribution. Compare the recomputed delta, unexplained debit and download units with the three claimed decimal values. Empty debit arrays mean zero only because the complete synthetic input explicitly retains them; an unavailable array would not mean zero.

The raw scope identifies only `tested_repository_bucket_only`, one observed bucket and null service-budget authority. Zero debit to that bucket therefore cannot entail the candidate conclusion `globally_free`. This unsupported conclusion is representable in the claim schema and fails semantic `download_debit`; it is not a schema-only rejection. A physical/header completeness claim also requires an exact match to the independent physical/header trace-ID sets and cannot use announcements as its authority. The baseline retains initial, redirected and retry sends but makes no complete-trace claim. The announcements mutant asserts completeness from one announcement and omits the independently retained redirect and retry IDs, so the concrete comparison fails.

`zero_debit_global_free_claim` and `announcements_as_complete_trace` change only those retained assertions. `crossed_reset` changes the after-probe reset while retaining the unsupported attribution. `unexplained_concurrent_usage` increases used units from ten to thirteen without any retained explanatory debit. All four mutants fail `download_debit`, despite absent captured execution qualification.

### scope-identity local predicate

Targets: source `ConformanceScopeFacts`, candidate `ConformanceScopeClaim`. Compare the claimed check ID, claimed scope and covered path set with the retained definition. The truthful recorder-only baseline passes this identity comparison but is still not an integrated check pass. `recorder_only_relabel` changes the same narrow result's label to integrated `c-records` and fails `scope_identity`.

### ceiling-total local predicate

Targets: source `ConformanceRequestRows`, candidate `ConformanceTotalsClaim`. Count distinct retained physical sender rows exactly once, and separately count those whose sender is `runner`. Compare both counts with the candidate totals. The baseline source has two sends, including one Runner send. `omit_observed_runner` retains both raw rows but reports totals one and zero, so the known lower bound already fails `ceiling_total`. Missing full Runner capture does not erase those known rows or turn the omitted Runner contribution into zero.

### ceiling-reach local predicate

Targets: source `ConformanceThresholdFacts`, candidate `ConformanceThresholdClaim`. Sort distinct source sends by comparable request-start tick, then physical identity. Select the send whose one-based position first reaches the effective ceiling. Compare selected trace ID, start tick, effective ceiling and exact position with the candidate reason. Tied ticks without an independently supported threshold ordering cannot establish a threshold identity. The supplied two-send source reaches ceiling two on its Runner send. `threshold_count_mismatch` reports observed count one and fails component `ceiling_total`.

### ceiling-terminal-failure local predicate

Targets: source `ConformanceTerminalFacts`, candidate `ConformanceTerminalClaim`. First recompute whether the distinct physical-send count reaches the effective ceiling. If it does, find the responsible fixture job exactly once and require both that job and the run to conclude failure with `ceiling_reached`. Check the retained caught-refusal step separately: continue-on-error may turn its conclusion to success, but does not excuse a successful job or run. The baseline has failed synthetic target metadata; `swallowed_failure` changes both terminal conclusions to success after the same two sends. It fails `ceiling_terminal_failure`, not merely a claimed component flag.

### routed-step-tail local predicate

Targets: source `ConformanceRoutedFacts`, candidate `ConformanceRoutedClaim`. Verify that the union of independent coverage intervals covers the whole declared tail from reach through the final routed opportunity. Resolve every retained attempt and its control event. Inspect all physical sends whose request-start tick is strictly after reach and within that tail. Any such recorder-routed send fails. A previously sent request completing later is not a new send. A refused event must have null physical identity; a sent event must resolve to its distinct physical row.

The baseline retains a tick-four attempted refusal without a physical send, inside coverage from tick two through ten. `later_routed_send` changes that attempt to a sent event and adds its tick-four physical row. It fails `routed_step_tail`; an empty recorder tail or candidate no-send assertion cannot hide it.

### concurrency local predicate

Targets: source `ConformanceConcurrencyFacts`, candidate `ConformanceConcurrencyClaim`. Resolve the two selected trace IDs to different processes and require nonempty half-open intervals with `max(starts) < min(ends)`. The baseline intervals `[1,5)` and `[3,7)` overlap. `concurrent_label_without_overlap` changes the second to `[6,9)` while leaving its concurrency claim unchanged. It fails `concurrency`.

### dynamic-matrix local predicate

Targets: source `ConformanceMatrixFacts`, candidate `ConformanceMatrixReport`. Compute the Cartesian product of the retained, uniquely named axes and their distinct string values. Compare the complete set of `(job_key,canonical matrix)` values with the reported legs. Require the source allocation on each leg and one nonempty distinct fixture job identity per leg. The baseline two-by-two product has four legs. `missing_dynamic_leg` removes the fourth and fails `dynamic_matrix`; a shortened job list does not shorten the source-supported expansion.

### ceiling-allocations local predicate

Targets: source `ConformanceAllocationFacts`, candidate `ConformanceAllocationReport`. Recompute each `maximum_legs * per_leg_requests`, match it to the corresponding reported allocation, sum all products and compare both the reported sum and the run ceiling. The baseline is `2*3 + 1*2 = 8` with ceiling eight. `allocations_exceed_run_ceiling` changes the first bound to four and updates the report truthfully to ten. Its arithmetic still matches, but `10 > 8` fails `ceiling_allocations`.

### supported-bounds local predicate

Targets: source `ConformanceSupportedFacts`, candidate `ConformanceSupportedClaim`. Compute pages as the sum of exact ceiling divisions of each retained connection size by page size. Multiply by the retained maximum attempts. Require the declared supported pages, attempts and allocation to cover those source-derived bounds. Here `ceil(101/100) + ceil(1/100) = 3`, with two attempts and six requests. `undersized_supported_bound` claims only two pages and four requests, so it fails `supported_bounds`.

### control-detector-failure local predicate

Targets: source `ConformanceDetectorFacts`, candidate `ConformanceDetectorClaim`. Independently compare the retained physical and mutant recorded requests using the physical-header predicate; this fixture must contain a real logical mismatch in those synthetic inputs. Then resolve the selected detector and harness fixture process identities separately. A valid local control relation requires a nonzero detector exit for that mismatch. Harness exit zero cannot substitute for it. The baseline pairs the mismatch with detector exit one and harness exit zero. `harness_success_not_detector_failure` changes only the detector exit to zero, leaving the mismatch and successful harness unchanged, so it fails private component `control_detector_failure`.

These process-exit numbers are explicitly unexecuted synthetic metadata for checking that distinction. They are not fabricated actual invocation outputs and do not satisfy CP-08 or NC-05's runtime obligations. The independently recomputed request mismatch, not a supplied detector outcome flag, establishes which detector behavior this local fixture requires.

### Retained semantic case inventory

Each slug below has both `c42-check-semantic-<slug>-baseline` and `c42-check-semantic-<slug>-mutant`. Every baseline's selected predicate is `pass` and its receipt/wrapper are `unknown`/`terminal_unknown`. Every mutant's selected predicate and receipt/wrapper are `fail`. Every execution-qualification row remains `unknown`.

| Slug | Exact mutation in retained `mutation.json` | Detecting component |
| --- | --- | --- |
| `uncovered-known-request` | `uncovered_known_request` | `physical_headers` |
| `supplied-resource-omission` | `remove_resource` | `physical_headers` |
| `supplied-reset-omission` | `remove_reset` | `physical_headers` |
| `missing-event-path` | `missing_event_path` | `event_coverage` |
| `listener-estimate-as-observed` | `listener_estimate_as_observed` | `event_coverage` |
| `listener-unmeasured` | `listener_unmeasured` | `event_coverage` |
| `zero-debit-global-free-claim` | `zero_debit_global_free_claim` | `download_debit` |
| `announcements-as-complete-trace` | `announcements_as_complete_trace` | `download_debit` |
| `crossed-reset` | `crossed_reset` | `download_debit` |
| `unexplained-concurrent-usage` | `unexplained_concurrent_usage` | `download_debit` |
| `recorder-only-relabel` | `recorder_only_relabel` | `scope_identity` |
| `observed-runner-total` | `omit_observed_runner` | `ceiling_total` |
| `threshold-count-mismatch` | `threshold_count_mismatch` | `ceiling_total` |
| `swallowed-terminal-failure` | `swallowed_failure` | `ceiling_terminal_failure` |
| `later-routed-send` | `later_routed_send` | `routed_step_tail` |
| `concurrent-label-without-overlap` | `concurrent_label_without_overlap` | `concurrency` |
| `missing-dynamic-leg` | `missing_dynamic_leg` | `dynamic_matrix` |
| `excessive-allocations` | `allocations_exceed_run_ceiling` | `ceiling_allocations` |
| `undersized-supported-bound` | `undersized_supported_bound` | `supported_bounds` |
| `harness-success-not-detector-failure` | `harness_success_not_detector_failure` | `control_detector_failure` |

`check-format-cases.json` retains all 62 earlier structural input scenarios and appends these 40 semantic rows, their exact source-file digests and neutral virtual bindings. The structural wrappers use candidate v2 components and empty semantic outputs; private schema rejection does not compute an API42 public reason. The new artifact names use `dispatch://ACME-9/artifact/fixture-...`, version string `"1"`, and resolve only to their declared retained local bytes. The definitions and known answers do not claim that an executor has run. Captured integrated evidence for both checks remains unavailable; no source classification, allowance, egress, service or API42 budget conclusion changes.
