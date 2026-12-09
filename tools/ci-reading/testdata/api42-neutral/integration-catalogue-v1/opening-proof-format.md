# API42 private opening and source-completeness proof, revision 1

## Status and scope

`opening-proof.schema.json` is the actual JSON Schema definition. It uses draft 2020-12. Its schema ID is `https://schemas.example.invalid/legion/api42/integration/v1/opening-proof.schema.json`. Resolve that ID and relative references from this fixed local catalogue. Do not use a network schema service.

This document defines semantic validation after structural validation. It does not claim a capture, complete history, equality result, measured price, service result or R5 pass. `evidence_kind: derived_synthetic` labels derived conformance input. `evidence_kind: captured` requires independently retained source bytes and provenance checks. The label itself proves neither provenance nor completeness.

This is a **private inner payload** for the existing `population.coverage_ref`, layout evidence and `inventory.frontier_ref`. It is not a replacement population type. It adds no API42 population, report, part or index member. Public index `parts` remains `{name,digest}`. Do not place this private payload, its EvidenceRefs, source links or identifiers in public Actions parts. Retained public bytes use the unchanged `ArtifactPayload` and `BoundArtifactMember` forms.

Authority is API-record contract v42, sections “Replay inputs”, “Reading demand”, “Independent population and completion membership”, “Closed population input and target derivation”, “Root derivation and raw page layouts” and “One own-token inventory”. The local governing copy is `../v47/reviewed/con-v42.md`. Approved producer requirements and checks are `../v48/spec48-body.md` and `../v48/verif47-body.md`. The publication instruction is [the architect's supplier and fixed-format decision](https://dispatch.internal.example/issues/ACME-1012/comments/d5d22750-5617-538d-8a33-e65055fc4446).

## Suppliers, readers and publication

| Input or action | Exact supplier | Readers and required checks |
| --- | --- | --- |
| Private opening payload and population projection | ACME-1012's manifest producer | `c-inventory-protocol`: closed shape, reference DAG, subject projection, source joins, complete derivation and negative cases below |
| Frozen event-source manifest | ACME-1012's manifest producer, using the approved source inventory | Producer, independent pod validator and ACME-1016 replay: complete event classification and independent target derivation |
| Frozen ready-arrival and copy population | ACME-1004's root-owned ready-arrival manifest | Producer and ACME-1016 replay: source PR, head, ready instant, copy and seed joins. The approved recorded-week manifest creates 9,440 copies |
| Frozen opening snapshot and workload bytes | The root capacity replay's sourced opening/workload inputs | Producer and ACME-1016 replay: pre-simulation identities, times, carry-in mapping and selected workload revisions |
| Raw responses, discovery, attempt and nested-job traversal | ACME-1012 S2b's shared raw-inventory reader, under the repository job's own `GITHUB_TOKEN` | `c-inventory`: all pages, independent B0, older reruns, deletion, actual run/attempt provenance and REST/GraphQL identity/timestamp equality |
| Layout, workflow, rerun and dependency bytes | ACME-1012 producer, from immutable retained workflow/input/source observations | `c-inventory-protocol` and `c-inventory`: revision selection, finite materialization, copied rows and execution identity |
| Actual acquisition/run provenance | Own-token reader artifacts, validated by the pod | Pod provenance checks in `c-reading` and `c-inventory`. The pod reads artifact/run/attempt provenance only, not population APIs or job logs |
| Offline pricing and weekly completion | ACME-1016 replay | `c-replay` and `c-inventory-protocol`: independent workload derivation, clipped counts, original item work, releases and unchanged 168-hour service |
| Receipt and completed-event evidence | Existing event/receipt producer, independently of this payload | `c-events` and the combined day reader. This proof cannot certify receipt completeness or supply event sums |

Publish the schema, this appendix and the integrated derived conformance inputs in this issue's future architect-reviewed `api42-integration-catalogue` bundle. The enclosing catalogue records the actual fixed artifact version, each member digest and the schema IDs after upload. No actual published locator or version is asserted here. Never substitute a mutable “latest” reference. Real captured payloads are separate evidence objects, each pinned at its own fixed version. Publishing a schema or derived fixture does not publish a real capture.

S2 remains the early recorder and legacy-reading delivery. S2b supplies the operational/shared reader. This format does not transfer source-proof ownership to ACME-1016 or authorize another collector.

## Closed field catalogue

Every listed member is required, including nullable members. Every object has `additionalProperties:false`. Only API42's `matrix` uses arbitrary recursive JSON. `T` means nonempty string. `ID` means a canonical positive decimal **string**. `N` means a nonnegative integer. `P` means a positive integer. `UTC` means the common UTC timestamp. `D` means `sha256:` plus 64 lowercase hexadecimal digits. `C` means a full lowercase 40-hex commit. `X?` means `X` or explicit null. `[X]` means an array with zero or more elements. Empty arrays do not establish completeness.

The common schema supplies `EvidenceRef`, `NullableEvidenceRef`, `RunAttempt`, `InventoryRef`, `BoundArtifactMember`, `MemberName`, `ObservedRequestId`, `Interval` and `JsonValue`. An EvidenceRef is exactly `{digest,files:[{artifact,version,digest}]}`. Each file version is a positive decimal string, never a number. The reference digest is SHA-256 of RFC 8785 JSON of the ordered `files` array. File digests bind retained file bytes.

| Object | Exact members and types |
| --- | --- |
| Root, 23 members | `schema_id`: constant schema ID above. `schema_revision`: constant `1`. `evidence_kind`: `derived_synthetic` or `captured`. `producer_revision`: C. `repository_id`: ID. `repository_name`: `owner/repo` string. `population_projection_digest`: D?. `source_domain`: SourceDomain. `replay_domain`: ReplayDomain. `inputs`: Inputs. `documents`: [Document]. `bindings`: [Binding]. `history_boundary`: HistoryBoundary. `time_maps`: [TimeMap]. `range_mappings`: [RangeMapping]. `traversals`: [Traversal]. `candidates`: [Candidate]. `event_mappings`: [EventMapping]. `layouts`: [Layout]. `attempt_mappings`: [AttemptMapping]. `source_jobs`: [SourceJob]. `unfinished_items`: [UnfinishedItem]. `gaps`: [Gap] |
| SourceDomain, 2 | `history_from`: UTC?. `capture_at`: UTC? |
| ReplayDomain, 3 | `simulation_from`: UTC. `covered_through`: UTC. `week`: common Interval |
| Inputs, 5 | `event_manifest_document_id`, `ready_arrivals_document_id`, `opening_snapshot_document_id`, `workload_document_id`, `query_profile_document_id`: T? each |
| Document, 10 | `document_id`: T. `role`: document-role enum below. `evidence_ref`: common NullableEvidenceRef. `member`: MemberName?. `bytes_digest`: D?. `media_type`: `application/json`, `application/x-ndjson`, `text/plain` or `application/octet-stream`. `producer_run`: RunAttempt?. `producer_revision`: C?. `inventory_ref`: InventoryRef?. `public_member`: BoundArtifactMember? |
| JsonLocation, 3 | `document_id`: T. `kind`: `json_pointer`. `pointer`: RFC 6901 JSON Pointer, including the empty pointer |
| JsonlLocation, 4 | `document_id`: T. `kind`: `jsonl_pointer`. `line`: P, one-based. `pointer`: RFC 6901 JSON Pointer within that line |
| ByteLocation, 4 | `document_id`: T. `kind`: `byte_range`. `start_byte`: N. `end_byte`: P. Byte range is half-open |
| SourceLocation | Exactly one of JsonLocation, JsonlLocation or ByteLocation |
| Subject, 2 | `document`: `proof`, `population`, `event_manifest`, `ready_arrivals`, `opening_snapshot`, `workload`, `demand` or `query_profile`. `pointer`: RFC 6901 JSON Pointer |
| Binding, 5 | `binding_id`: T. `subject`: Subject. `source_locations`: [SourceLocation]. `derivation`: derivation enum below. `value_digest`: D? |
| HistoryBoundary, 5 | `basis`: `repository_creation`, `complete_pre_actions_history`, `retained_bootstrap` or `unknown`. `source_start`: UTC?. `replay_start`: UTC?. `retained_through`: UTC?. `binding_ids`: unique [T] |
| TimeMap, 5 | `time_map_id`: T. `source_anchor`: UTC?. `replay_anchor`: UTC?. `offset_ns`: canonical signed decimal string or null. `binding_ids`: unique [T] |
| SourceWireRange, 3 | `start`: UTC?. `end`: UTC?. `bounds`: `closed`, `half_open` or null |
| ReplayWireRange, 3 | `start`: UTC. `end`: UTC. `bounds`: `closed` or `half_open` |
| RangeMapping, 5 | `range_id`: T. `source`: SourceWireRange. `replay`: ReplayWireRange. `time_map_id`: T?. `binding_ids`: unique [T] |
| TraversalScope, 5 | `range_id`: T?. `source_run_id`: ID?. `attempt`: P?. `source_job_id`: ID?. `suite_slot`: T? |
| Page, 13 | `index`: N. `requested_at`, `received_at`: UTC? each. `request_ids`: [ObservedRequestId]. `response_status`: integer 100 through 599 or null. `cursor_in`, `cursor_out`: T? each. `has_next`: boolean or null. `total_count`, `row_count`: N? each. `response_location`: SourceLocation?. `row_locations`: [SourceLocation]. `binding_ids`: unique [T] |
| Traversal, 12 | `traversal_id`: T. `purpose`: `creation`, `attempts`, `jobs`, `metadata` or `history`. `scope`: TraversalScope. `family_id`: `family-<digits>` or null. `transport`: `rest`, `graphql` or null. `page_size`, `result_limit`: P? each. `parent_traversal_id`: T?. `split_children`: [T]. `capture_at`: UTC?. `pages`: [Page]. `binding_ids`: unique [T] |
| CandidateAttempt, 5 | `attempt`: P. `started_at`, `completed_at`: UTC? each. `layout_id`: T?. `binding_ids`: unique [T] |
| Irrelevance, 2 | `days`: [common Interval]. `binding_ids`: unique [T] |
| Candidate, 12 | `source_id`, `source_event_id`: T? each. `source_run_id`: ID. `created_at`: UTC?. `workflow_path`, `event_name`: T? each. `workload_revision`: C?. `availability`: `available`, `deleted`, `inaccessible` or `unknown`. `discovered_by`: [T]. `attempts`: [CandidateAttempt]. `irrelevance`: Irrelevance?. `binding_ids`: unique [T] |
| SourceEventKey, 2 | `source_id`, `source_event_id`: T each |
| CopyWitness, 10 | `copy_identity`: T. `source_pr_identity`: T?. `final_head`: C?. `source_ready_at`, `replay_ready_at`: UTC? each. `time_map_id`: T?. `ready_locations`, `opening_locations`, `workload_locations`: [SourceLocation] each. `binding_ids`: unique [T] |
| EventMapping, 13 | `source_id`, `source_event_id`: T each. `source_kind`, `scaling_rule`: API42 enums below. `source_run_ids`: [ID]. `source_at`: UTC?. `parent_source`: SourceEventKey?. `finite_slot_count`: N?. `manifest_locations`, `opening_locations`, `workload_locations`: [SourceLocation] each. `copies`: [CopyWitness]. `binding_ids`: unique [T] |
| JobKey, 3 | `job_key`: T. `matrix`: common JsonValue. `ordinal`: N |
| CopyOrigin, 4 | `attempt`: P. `job_key`: T. `matrix`: common JsonValue. `ordinal`: N |
| RawJob, 13 | `job_key`: T. `matrix`: common JsonValue. `ordinal`: N. `suite_slot`: T?. `materialization`: `created` or `potential`. `kind`: `executed`, `copied`, `skipped` or `unstarted`. `origin`: CopyOrigin?. `source_job_id`, `source_check_run_id`: ID? each. `source_started_at`, `source_completed_at`: UTC? each. `conclusion`: conclusion enum below or null. `binding_ids`: unique [T] |
| Dependency, 3 | `prerequisite`, `dependent`: JobKey each. `binding_ids`: unique [T] |
| Layout, 10 | `layout_id`: T. `workload_revision`: C. `workflow_path`, `event_name`: T each. `attempt_scope`: `first` or `rerun`. `rerun_rule`: `all_jobs`, `failed_and_dependents` or null. `count_basis`: `exact` or `upper_bound`. `jobs`: [RawJob]. `dependencies`: [Dependency]. `binding_ids`: unique [T] |
| AttemptMapping, 12 | `source_run_id`: ID. `attempt`: P. `source_id`, `source_event_id`, `copy_identity`, `time_map_id`, `layout_id`: T? each. `population_pointer`: JSON Pointer or null. `workload_locations`: [SourceLocation]. `failed_jobs`: [JobKey]. `rerun_rule`: `all_jobs`, `failed_and_dependents` or null. `binding_ids`: unique [T] |
| SourceJob, 4 | `source_run_id`: ID. `attempt`: P. `layout_id`: T?. `job`: RawJob |
| UnfinishedItem, 6 | `item_id`: `item-[0-9]{1,6}`. `item_projection_digest`: D?. `unfinished_at`, `opening_required_from`: UTC? each. `source_locations`: [SourceLocation]. `binding_ids`: unique [T] |
| GapScope, 4 | `item_ids`: [item ID]. `source_run_ids`: [ID]. `layout_ids`, `range_ids`: [T] each |
| Gap, 4 | `code`: gap enum below. `scope`: GapScope. `subject_pointers`: [Subject]. `source_locations`: [SourceLocation] |
| TraversalArithmeticScope, 3 | `family_id`: family ID. `traversal_ids`: unique [T]. `count`: constant `retained_required_pages` |
| ProvenanceQualification, 7 | `predicate`: constant `own_token_artifact_provenance`. `repository_id`: ID. `workflow_path`, `default_branch`: T. `producer_revision`: C. `producer_run`: RunAttempt?. `inventory_member`: BoundArtifactMember? |
| PredicateScope, 9 | `predicate`: the closed OP/binding enum. `proof_document_id`, `completion_day_document_id`, `arithmetic_scope_document_id`, `qualification_context_document_id`: T? each. `source_document_ids`, `traversal_ids`, `layout_ids`: unique [T] each. `item_ids`: unique [item ID] |

There are 46 local definitions, including 36 closed object definitions. The root is a further closed object. These 37 object shapes declare 238 direct fields. Reused common definitions are not included in those counts.

### Fixed enums

- Document roles: `repository_history`, `bootstrap`, `event_manifest`, `ready_arrivals`, `opening_snapshot`, `workload`, `raw_response`, `request_journal`, `workflow_source`, `rerun_policy`, `layout_bound`, `item_source`, `query_profile`, `normalized_inventory`.
- Source kinds: `selected_pr`, `outside_pr`, `branch_push`, `schedule`, `manual`, `workflow_chain`, `queue`, `carry_in`.
- Scaling rules: `arrival_copy`, `once_at_recorded_time`, `parent_completion`, `simulated_queue`, `explicit_bound`.
- Conclusions: `success`, `failure`, `neutral`, `cancelled`, `skipped`, `timed_out`, `action_required`, `startup_failure`, `stale`, `unknown`. A cancelled resource retains its execution/skipped/unstarted classification separately.
- Derivations: `identity`, `decimal_id`, `utc_timestamp`, `time_translation`, `workflow_expansion`, `history_continuity`, `wire_policy`, `finite_bound`, `rerun_policy`, `dependency_edge`, `copy_origin`, `irrelevance`.
- Gap codes, 18 values: `history_boundary_unknown`, `source_interval_uncovered`, `capture_uncovered`, `source_missing`, `identity_unjoined`, `attempt_unknown`, `page_unclosed`, `capped_range`, `deleted_candidate`, `inaccessible_candidate`, `layout_missing`, `materialization_unknown`, `scaling_unproved`, `rerun_policy_missing`, `dependency_missing`, `copy_origin_missing`, `suite_mapping_unknown`, `unfinished_work_unproved`.

## Canonical bytes, ordering and cycle-free subjects

Let `J(x)` be RFC 8785 canonical UTF-8 JSON. Let `H(x)` be `sha256:` plus lowercase SHA-256 of `J(x)`. Hash retained file/member **bytes** directly for `bytes_digest`. Hash parsed values with `H` only where this appendix says so. Reject duplicate JSON object keys before canonicalization. Preserve integer IDs as strings without floating-point conversion.

Use unsigned UTF-8 byte comparison for text. Use arbitrary-precision numeric comparison for ID values when this section specifies numeric order. Normalize equivalent UTC instants before ordering. Do not change a source instant's precision or membership to obtain that normalization.

| Array | Required order and uniqueness |
| --- | --- |
| `documents`, `bindings`, `time_maps` | Respective ID as UTF-8 bytes. Unique ID |
| `range_mappings` | Replay start instant, replay end instant, bounds bytes, then range ID bytes. Unique range ID |
| `traversals` | Traversal ID bytes. Unique ID. A split tree must also be acyclic |
| `candidates` | `J([source_id,source_event_id,source_run_id])` bytes. Unique source run ID within the repository |
| Candidate `attempts` | Numeric attempt. Unique attempt |
| `event_mappings` | Source ID bytes, source event ID bytes. Unique pair |
| `copies` | Copy identity bytes. Unique copy identity within that source event |
| `layouts` | Layout ID bytes. Unique layout ID |
| Layout `jobs`, `failed_jobs` | Job key bytes, `J(matrix)` bytes, numeric ordinal. Unique JobKey |
| `dependencies` | Prerequisite JobKey order, then dependent JobKey order. Unique edge |
| `attempt_mappings` | Numeric source run ID, numeric attempt, null-first copy identity bytes, null-first time-map ID bytes. Unique complete key |
| `source_jobs` | Numeric source run ID, numeric attempt, then JobKey order. Unique complete key. Source API IDs remain separately checked |
| `unfinished_items` | Item ID bytes. Unique item ID |
| `pages` | Numeric page index. Unique page index within its connection traversal |
| `request_ids` | Numeric run ID, numeric run attempt, then `request` bytes. No duplicate reference within one page |
| `binding_ids`, `discovered_by`, `split_children` | UTF-8 bytes without duplicates |
| Event `source_run_ids` | Numeric source run ID without duplicates |
| Source-location arrays | `J(location)` bytes without duplicates, **except** `Page.row_locations` below |
| `Page.row_locations` | Exact raw response row order. Retain duplicate wire rows and their separate locations |
| Irrelevance `days` | Start instant, then end instant, without duplicate intervals |
| Gap scopes | Item/layout/range IDs by bytes, run IDs numerically, without duplicates |
| `subject_pointers` | Document selector bytes, pointer bytes, without duplicates |
| `gaps` | Code bytes, then `J(scope)` bytes, then `J(subject_pointers)` bytes, without duplicates |

Matrix objects use `J(matrix)`, not stringified JSON. Preserve all matrix values, including null, booleans, arrays and nested objects. Objects within matrix are the only intentionally open objects.

### Population projection

`population_projection_digest` is `H(P)` for this exact non-reference projection of the existing population:

1. Copy exactly `schema_version`, `producer_revision`, `repository_id`, `simulation_from`, `covered_through`, `creation_ranges`, `opening_runs` and `layouts`.
2. In every copied layout, omit only `evidence_ref`.
3. In every copied layout job, omit only `source_job_ref`.
4. Preserve every other value and array order exactly.

Do not include population `source_digest`, `coverage_ref`, `reader_schedule` or `reader_invocations`. Their independent schemas and checks remain required. Do not embed a digest or EvidenceRef of the containing population, demand document or this proof. The existing population `source_digest` still uses API42's original full-object rule after the outer references are assigned.

For an unfinished item, `item_projection_digest` hashes its exact original item after removing its base `evidence_ref`. For an inventory item, also remove `inventory.frontier_ref` and `inventory.population_ref`. For a control item, also remove `control.population_ref`. Remove no other member. In particular, preserve `source`, `window`, `cost_rule`, `selection`, `read_mode`, release and page rules.

`Binding.value_digest` is `H(the value selected by Binding.subject)`. It is a comparison checksum, not authority. A binding cannot select itself, the proof root or another ancestor containing its own digest. Source documents must form an acyclic reference graph. They cannot depend on this proof or its outer population/demand reference. Frozen inputs are independently retained predecessors. These rules avoid a cycle through coverage_ref, layout evidence or row evidence.

A null projection or binding digest represents unavailable binding evidence. It never means the empty projection. A supplied digest mismatch is invalid input, not missing evidence.

## Semantic validation predicates

Structural acceptance grants no population, price, source, run or service credit. The producer validates applicable retained-source predicates. Replay applies the offline subset described in S11. The pod checks only its explicit artifact/run provenance scope. Missing proof remains representable. Do not add a `complete`, `validated` or equivalent assertion.

### Explicit selected predicates

Every semantic opening case supplies one `operation_input` named `predicate-scope`.
It validates against `opening-proof.schema.json#/$defs/PredicateScope`.
Its `predicate` selects the OP row or named binding predicate below.
Its document IDs and object IDs select the input scope before any output is computed.
Expected observations, descriptions and component labels never select behavior.
Every listed component computes the same selected predicate on the same documents.
A subset operation does not certify unrelated source, price, journal, service or production predicates.

`source_document_ids`, `traversal_ids`, `layout_ids` and `item_ids` are unique and sorted by UTF-8 bytes.
Each selected ID must resolve exactly once.
A referenced document with explicit missing evidence stays missing evidence, not an empty source.
A contradictory supplied reference or association is invalid.
An empty selection does not assert a complete empty population.
The OP rule still requires its independent source evidence.

| Predicate | Selected computation |
| --- | --- |
| OP01–OP03 | Source availability, independent B0, or independent candidate-frontier authority, respectively |
| OP04 | Complete old-run attempt enumeration and the separate completion-day execution sets |
| OP05–OP08 | Paid bisection, non-progressing capped interval, required page closure, or raw wire membership, respectively |
| OP09–OP13 | Per-item capture coverage, deleted-candidate relevance, nested accessibility, full raw-row membership, or actual identity/attempt joins, respectively |
| OP14–OP18 | Selected layout materialization, layout revision/event, rerun selection, dependency closure, or copy origins, respectively |
| OP19–OP23 | Arrival copies, independent calendar events, parent/queue events, finite carry mapping, or time translation, respectively |
| OP24 | Original unfinished-item binding and full rule, zero historical credit, and the unchanged legacy pre-simulation coverage rule |
| `traversal_scope` | S4 connection scope against the retained request |
| `retained_bytes` | S1 retained-byte digest against the selected source bytes |
| `population_projection` | The exact non-reference population projection digest defined above |
| `own_token_artifact_provenance` | The artifact/run prerequisite in `qualification_context_document_id`, with no population or job-log read |

For OP04 and OP12, `completion_day_document_id` selects a common `Interval` operation input.
Cases 7 and 20 use `[2026-02-02T00:00:00Z,2026-02-03T00:00:00Z)`.
This interval selects completion membership only.
It does not change the separately supplied inventory item's selector.

For OP07's retained-page arithmetic, `arithmetic_scope_document_id` selects `TraversalArithmeticScope`.
Its `family_id` resolves to the retained query family.
Its sorted `traversal_ids` select the source-bound connection pages.
Require the source endpoint's terminal policy and every required page.
Count physical requests once by their observed request identities.
Apply that family's explicit controlled price to those requests.
Case 54 therefore counts its full page and its required empty page, not two invented connections.

For actual provenance, `qualification_context_document_id` selects `ProvenanceQualification`.
Its repository, workflow, default branch and producer revision define the required own-token boundary.
Its nullable run and inventory member hold the supplied production evidence.
Case 49 supplies null for both.
Its `proof_document_id` is null and its source, traversal and layout selections are empty.
The pod checks only these artifact/run prerequisites.
It neither validates the opening source derivation nor reads population APIs or job logs.

A `field_schema` case has empty observations, item states and reasons.
Its `accept` or `reject` outcome describes structural validation only.


### S1. Resolve retained bytes and each field mapping

1. Resolve each non-null input document ID to exactly one Document of the matching role.
2. Resolve every SourceLocation and binding ID exactly once. Reject a dangling or conflicting supplied reference.
3. Verify each EvidenceRef's fixed versions, file digests and canonical files digest.
4. Resolve `member` inside the retained file/container when present. A null member means the retained file itself.
5. Verify `bytes_digest` against the exact selected bytes, before parsing or normalization.
6. If `public_member` exists, verify those original Actions bytes and their digest too. They must equal the retained private copy.
7. Verify own-token artifacts against repository, workflow, branch/proof-branch, producer revision, actual run and attempt provenance.
8. For current acquisition bytes, verify the same canonical `inventory_ref` used by the request view and day match. Historical bootstrap captures remain source evidence, not transferable progress.
9. Resolve JSON Pointers without coercion. Resolve JSONL lines before applying their pointer. Require `0 <= start_byte < end_byte <= byte_length`.
10. Bind every asserted identity, relevant time, wire convention, scope, cardinality, materialization and origin to retained source fields. A row locator without its required field mappings is insufficient.

`normalized_inventory` bytes alone do not establish raw completeness. Join their fields to original response rows and the closed source traversal. A copied manifest, a signature, an asserted flag or a matching checksum is not an independent source.

Each Binding derivation has this meaning:

| Derivation | Required computation or proof |
| --- | --- |
| `identity` | Source field and subject have equal `J` values. No coercion |
| `decimal_id` | Convert an independently preserved integer/string ID to its canonical positive decimal string. Reject loss, sign, fractions or an ambiguous rounded number |
| `utc_timestamp` | Parse the retained timestamp with its stated zone. Convert to the same UTC instant without truncation |
| `time_translation` | Apply S3's source anchor and signed integer offset. Check every selected timestamp |
| `workflow_expansion` | Expand the pinned workflow and its retained input dimensions under S8. Check every logical slot |
| `history_continuity` | Check the complete B0/bootstrap/retention chain under S2. Do not infer continuity from a minimum timestamp |
| `wire_policy` | Join the actual endpoint/query template, variables and response pagination fields to S4. An output filter proves no wire convention |
| `finite_bound` | Recompute a finite maximum from independently retained workflow/input limits or a source-backed manifest bound. Verify every allowed dimension and slot. A declared count alone fails |
| `rerun_policy` | Match the selected revision, actual rerun action and policy to S9 |
| `dependency_edge` | Match the pinned workflow/input dependency edge to its two exact JobKeys |
| `copy_origin` | Join the retained resource and its earlier actual execution under S9. Equal labels or times fail |
| `irrelevance` | Prove absence of relevant completions and further relevant attempts through the fixed capture under S6 |

Bindings with no source locations, inaccessible bytes or null checksums cannot establish their claim. Keep their affected scope unknown. A raw field's actual null can have a valid binding and `H(null)`. That differs from a missing binding. For example, a source-proven null start on a skipped row is legal metadata, not grounds to discard the row.

### S2. Prove B0 independently

The repository ID/name relation must match the pinned source and the population. `source_domain.history_from` is the source-history boundary. `history_boundary.source_start` must equal it. `history_boundary.replay_start` must equal the earliest declared population creation-range start, B0 in replay time.

The boundary proof must establish one of these facts:

- Repository creation, with complete retained Actions history from creation through source capture.
- Complete retained history proving that no Actions run predates the selected source boundary.
- A previously independently closed bootstrap from the real repository-history boundary, plus a continuous retained discovery/attempt chain through capture.

For a retained bootstrap, revalidate the original boundary and every interval in its chain. A checkpoint name or its newest timestamp is not proof. Require matching repository identity and no gap from initial history to `retained_through`. Require `retained_through` to cover the source capture fence. Then verify S3's source-to-replay mapping.

The earliest returned run, minimum creation-range start, current API retention period, receipt list and open-parent set prove none of these facts. No 30/35-day cutoff or status/eligibility pruning is allowed. A safe narrower acquisition requires independent source proof covering every excluded run's possible relevance. Otherwise retain the conservative whole-history frontier.

`basis: unknown`, null required boundary fields, or an incomplete retention chain produces `source_coverage`. A genuine lack of historical bytes remains unknown. It does not justify an invented complete bootstrap.

### S3. Separate source and replay domains

Source timestamps and production run/job/check IDs occur in `candidates`, `source_jobs`, page observations and source locations. Replay timestamps occur in `replay_domain`, RangeMapping.replay and the existing population. Neither domain borrows the other's ID space.

For each TimeMap with known evidence, use exact integer nanoseconds:

`replay_ns(t) = source_ns(t) + offset_ns`

`offset_ns = replay_ns(replay_anchor) - source_ns(source_anchor)`

Require signed INT64 range for every stored offset. Require the retained source/copy relation to justify that translation over the claimed interval. One map cannot cover a change in translation. Use separate source-proven maps where copy placement differs. Preserve null/unknown timestamps and their source meaning. Never replace them with an anchor, boundary or current time.

Range mappings, CopyWitness and AttemptMapping must name the map that applies to their source/copy. Compare mapped source creation, attempt and actual job execution times with population/workload fields. Require workflow path, event and selected workload revision joins too. Reject a contradictory supplied translation. Missing or ambiguous translation yields `source_coverage` for the affected scope.

The union of mapped source-history coverage must substantiate every replay range and opening instance needed through each capture. No affine mapping of unrelated endpoints proves a nonuniform event/copy mapping. The consumer derives each target run ID from its own frozen workload reading. No target run ID list exists in this payload.

### S4. Close creation ranges, bisection and pages

A creation traversal names one RangeMapping through `scope.range_id`. Its other scope fields are null. Attempt traversal names a run with null attempt. Job traversal uses the source-proven run, attempt or suite connection. Metadata traversal identifies its actual run/attempt/job scope. The endpoint evidence must prove the chosen connection unit. A current `runAttempt` field does not prove an attempt-scoped jobs query.

For each source discovery root:

1. Verify source wire start, end and `closed` or `half_open` bounds from actual request bytes and endpoint evidence.
2. Verify page size and result limit from the pinned query family and source response semantics.
3. Require page index zero even for an empty range or connection.
4. Match every page's request IDs to retained physical request evidence. Preserve failures, redirects, retries and refetches.
5. Check `requested_at <= received_at` where both are known. Bind observations to the source run/attempt and capture scope.
6. Check every `row_location` against the response array in raw wire order. Check `row_count` against its actual raw length.
7. Check `total_count`, `has_next`, input/output cursor and next-page linkage against retained response fields/headers.
8. Require contiguous zero-based indices. REST page n uses index n-1. GraphQL index counts cursor hops.
9. Require the last page's source-proven terminal condition. Preserve an empty terminal page whenever the endpoint traversal requires or actually reads it.
10. Reconcile every source count with the corresponding raw rows under the endpoint's documented duplicate and cap policy.

An absent `hasNextPage`/Link field is not automatically false. A null count is not zero. An empty 404/403 body is not a successful terminal page. All relevant nested connections require their own closure, including empty connections and later attempt pages.

For a range whose source `total_count > result_limit`, retain and pay the probe. It cannot be a closed leaf. Require exactly two child traversals. Their parent link must return to that probe. Split at the midpoint floored to an integer UTC second. Verify the child wire ranges cover the parent's range under its proven endpoint convention. Recurse until every leaf closes. Count the original probe once. Reuse an uncapped leaf probe as its first page without charging that page twice.

An interval that cannot split with progress remains unclosed. This includes a one-second interval still above the result limit. Never truncate it or treat capped results as exhaustive. Discovery cannot close with an unknown relevant count, cursor, interval or snapshot-consistency relation.

Source capture is a fixed historical scope, not the maximum response timestamp. Retained snapshot/closing evidence must establish coverage through that fence despite mutable pagination and new attempts. Read timestamps alone do not establish a consistent snapshot. A later metadata observation cannot silently overwrite an earlier attempt. Missing consistency evidence leaves the affected source scope unknown.

### S5. Clip and pay wire membership before deduplication

For item day D, replay capture is exactly `capture(D) = r(D) = D.end + 24 hours`. Verify population `covered_through` covers that full capture. Clip the population's declared discovery ranges at B0 and capture(D). Preserve each source-proven closed/half-open wire convention. Derive the corresponding actual source/query scope through S3.

Closed ranges use `start <= created_at <= end`. Half-open ranges use `start <= created_at < end`. For each clipped query and every bisection probe, count all independently derived target runs and covered opening runs in that wire scope. Pay each overlapping midpoint/boundary occurrence in every query that returns it. Deduplicate only the candidate identity set after wire pricing.

An empty queried range still costs its first page. Different overlapping ranges remain different connections. Identical canonical roots in one family identify one connection. Identical roots in different families remain separate. Use API42's exact nested-array connection keys, timestamp normalization, root order and digest rules. Pricing keys use replay target IDs. Runtime keys use source-proven production IDs. Never mix them in one report digest.

Do not charge the whole week's discovery to every day. Do not shorten a day's range without source proof. A half-open completion-day filter cannot turn a closed wire request into a half-open request. Missing/deleted wire membership or a missing capture interval yields `source_coverage`, with observed paid lower bounds retained.

### S6. Retain all candidates, attempts and tombstones

The candidate set is the distinct union of every independently discovered source run ID from B0 through capture. Include bootstrap-retained roots, internal-probe discoveries, already completed, failed, cancelled, replaced, deleted and pre-simulation runs. Envoy receipts and recorder observations cannot add authority to or remove members from this set.

Require each candidate's `discovered_by` links to real source discovery/retention traversals. Require all candidate attempts through capture, with complete attempt traversal or equivalent independently proven attempt enumeration. A latest-attempt object alone fails. Comparing attempt counts from different observations cannot gate raw page reads.

A deleted/inaccessible candidate remains in the frontier and in paid acquisition work. Match deletion/tombstone/inaccessibility observations to retained bytes. An original population tombstone remains unresolved unless independent evidence closes it. A later empty response, absent receipt or status change does not close it.

An Irrelevance row can apply only to its listed half-open days. Its source evidence must prove all relevant attempt/job histories through capture and no completion in those days. Alternatively, it must prove an equally strong exclusion for that exact source identity and scope. Parent completion alone is insufficient. A missing job page or an unobserved older rerun defeats irrelevance. Unproved irrelevance keeps the affected day UNKNOWN.

### S7. Prove complete raw rows and distinct execution membership

For every candidate connection, reconcile all raw job rows with `source_jobs`, before any day or request-record filtering. Join by repository, production run ID, **actual attempt**, JobKey and independently mapped job/check identities. Preserve every skipped, unstarted, cancelled and copied resource row. `source_job_id` and `source_check_run_id` are distinct fields. Never infer one ID from the other.

A SourceJob joins exactly one candidate attempt. A known layout ID resolves to the selected Layout. Distinct wire occurrences of the same actual resource can normalize once only after their identities and fields agree. Retain the wire occurrences and all paid calls. Conflicting observations require an explicit source-consistent reconciliation, not latest-wins replacement.

The source proof must establish each needed actual timestamp and identity. A null start alone does not mean a row is missing or never executed. A source-proven open parent's null completion does not remove its completed jobs. Missing required identity/attempt/time evidence yields `source_coverage` for the affected membership.

Derive these sets separately for day D:

- Actual originating job executions whose completion is in `[D.start,D.end)`.
- Actual run attempts whose attempt completion is in that interval.

A job completion does not imply parent completion. A resource creation/update timestamp or new resource ID does not prove a new execution. Do not fill either set from receipts, the recorder's started/non-skipped view or exporter totals.

Request-record coverage applies its existing projection to these same retained raw bytes and the same canonical inventory_ref. Day matching uses the full metadata population. These are two views of one acquisition, not two collectors. Neither view certifies the other's independent recorder/receipt evidence.

### S8. Select and substantiate raw layouts

Layout identity and all seven logical job members reuse API42 population semantics. The logical members are `job_key`, `matrix`, `ordinal`, `suite_slot`, `materialization`, `kind` and `origin`. Bind the population layout's `evidence_ref` and each job's `source_job_ref` to the appropriate retained raw/workflow evidence. Do not change their existing outer wire shape.

A proof Layout's RawJob observations are evidence exemplars for that logical layout. Their production IDs and timestamps do not become IDs/times of each replay copy. `source_jobs` holds each actual captured source attempt separately. Reusing a logical layout never copies an exemplar's production API IDs into another source attempt or target run.

Select the layout by exact workload revision, workflow path, event and attempt scope. Attempt 1 requires `first` and null rerun_rule. Later replay-created attempts require `rerun` and the actual selected policy. Duplicate/conflicting layout keys are invalid.

For `count_basis: exact`, independently prove complete raw materialization for the selected workload/input. A start/completion event stream cannot prove skipped or unstarted rows. For `upper_bound`, prove a finite maximum across every allowed matrix/input/conditional dimension. Include every potential raw resource slot. `materialization: potential` is legal only under such a proven upper-bound layout. Potential rows are pricing bounds, not observed jobs or actual production IDs.

An empty layout needs positive source proof of zero raw rows and its closed empty pages. A missing layout is not an empty layout. Unknown dynamic cardinality, unsupported materialization, missing source fields or absent finite bounds yields `source_coverage`. Source API IDs needed at runtime must have real mappings. Logical pricing keys authorize no invented API IDs.

### S9. Prove reruns, dependencies and copy origins

For `all_jobs`, re-execute the selected complete raw job set. For `failed_and_dependents`, start from the source-proven failed JobKeys for that actual rerun. Compute the transitive dependent closure using the pinned dependency graph. Require every edge to resolve to existing JobKeys. Reject a cycle where the source workflow requires a DAG. Re-execute that closure. Represent retained unchanged resources as copied rows.

Every copied row has non-null CopyOrigin. Every other kind has null origin. Within one source run, the origin attempt must be strictly earlier. Resolve the full origin JobKey, not only its display name. Follow copy chains to one actual originating execution without cycles. Verify the retained source fields establish both resource retention and that execution identity.

A new API job/check ID, equal name, equal timestamps or mutable attempt metadata cannot prove a copy or a new execution. Missing rerun policy, failed-set proof, dependency closure or copy origin yields `source_coverage`.

Count copied resource rows in raw API page prices. Count each originating execution once in completion-day execution sets. Use `suite_slot` only when source evidence proves stable suite/attempt grouping. A null or ambiguous required suite mapping remains `source_coverage`.

### S10. Independently derive event, opening and target populations

Join each candidate/opening source row through `source_id`, `source_event_id` and `source_run_id` to the frozen event-source manifest. Match workflow/event/revision too. Every relevant manifest event class needs a sourced rule. A manifest `coverage_complete` flag cannot replace its external coverage evidence. Reconcile `recorded_count` with retained source rows, not with this payload's assertion.

Independently derive target instances from the frozen inputs:

| Rule/class | Required derivation |
| --- | --- |
| `arrival_copy` | Follow the root-owned ready-arrival copy relation. Join source PR identity, final head, ready time, seed provenance and each copy identity. Compare every CopyWitness with those retained rows and the independent workload. Never multiply baseline runs by ten |
| `once_at_recorded_time` | Use the event once, with independent evidence that target arrivals do not change it. For independent cron, expand the pinned UTC calendar schedule. Preserve distinct simultaneous firings |
| `parent_completion` | Generate each workflow-chain child exactly once for its corresponding replayed parent. Join `parent_source` and workload completion evidence |
| `simulated_queue` | Derive only simulator-created queue events from its pinned workload/state. Recorded queue counts cannot supply target counts |
| `explicit_bound` and `carry_in` | Derive each finite sourced mapping/bound from retained source and opening input. Recompute the bound and placement. `finite_slot_count` is a checked claim, not count or release authority |

For carry-in/opening rows, use the same source event/copy relation. Preserve their original source IDs through time translation. The original population `opening_runs.created_at` is pre-simulation replay time. Map every opening attempt and selected layout. Include older completed runs that can rerun, not only still-open parents.

An AttemptMapping joins its source run/attempt to its copy and independently selected layout/time relation. `population_pointer` selects its existing opening row/attempt when applicable. It is null for a replay-created attempt without such an opening row. `workload_locations` identify the consumer-readable workload evidence. Required maps cannot be replaced by a supplied target-ID list or by the number of mapping rows.

A supplied CopyWitness or mapping row is only a comparison witness. Producer and independent reader/replay enumerate their own expected source/copy/event sets. Require set equality with the witnesses, retaining multiplicity where source rules require it. Missing mapping or unproved scaling yields `source_coverage`. Contradictory supplied identities, duplicate keys or conflicting associations are invalid.

### S11. Preserve original unfinished work and reader boundaries

For each UnfinishedItem, independently establish unfinished work at the opening boundary from its retained requesting/state evidence. Match the exact original item projection digest. Keep its full original selector, source, rule and traversal. Apply that rule to the complete target-load population. No field grants historical-page credit, remaining-baseline substitution or extra service time.

An inventory day before simulation_from can receive a source proof only when its complete target population, raw layouts, wire acquisition and scaling are evidenced. Otherwise it has `source_coverage`. API42's unchanged legacy rule separately says a legacy window starting before simulation_from remains `source_coverage`. This payload does not override that rule or replace a legacy window with fixed_cost.

Preserve release_at and the original week eligibility. A release at week.end belongs to the next schedule. A late in-week release without a service-grid hour remains unread. Carry-in receives only the existing service starting at the first hour. The opening proof does not change FIFO, ceil-to-hour release or the 168-hour deadline.

The producer validates actual source, raw acquisition and source-completeness facts. The pod checks already authorized own-token artifact/run provenance only. It reads no population API or job log. ACME-1016 replay makes no live API or job-log read. It checks closed shapes, immutable local bindings, source/event/workload joins, independent target derivation, clipping/counts, releases, ownership and already-validated production assignment/report joins. This format creates no new replay trust authority and no exemption from invocation or journal proof.

### S12. Derive outcomes, never trust declared gaps

`gaps` records known missing evidence. The validator must also discover undeclared gaps. An empty array is not a closure certificate.

- Unknown/missing B0, source interval, capture scope, identity, attempt, page, deleted/inaccessible relevance, layout, scaling, rerun, dependency or copy evidence yields `source_coverage` for affected items/days.
- Missing source-to-invocation/control-count or ownership evidence retains API42 `cost_unknown`. This opening payload cannot replace the invocation proof.
- Missing price, charge, finite recovery bound or independent call journal retains `cost_unknown`, even when data completeness is proven.
- Bad closed shape, duplicate/conflicting key, illegal supplied combination, reference/digest mismatch or contradictory supplied association follows API42 `demand_invalid`.
- Missing source bytes or an unresolved well-formed null is missing evidence, not automatic `demand_invalid`.

Retain all known request/charge lower bounds and independent known failures. Unknown inputs cannot turn a known failure into a pass. Complete data does not prove request cost. A complete source inventory does not prove receipt completeness. Missing repository B evidence does not invalidate independently proven repository A evidence.

## Derived conformance coverage

The following 24 cases are normative inputs to the parent's integrated conformance catalogue. They are **DERIVED synthetic cases**, not real captures. Construct their retained source bytes and mappings synthetically. A passing synthetic source closure proves validator behavior only.

| Case | Synthetic condition | Required outcome |
| --- | --- | --- |
| OP01 | Add an unknown object member or duplicate key. Separately omit source bytes while keeping a valid closed shape | Unknown member/key is invalid. Missing bytes are representable and yield source_coverage |
| OP02 | Set B0 to the first returned run without repository-history or bootstrap proof | source_coverage despite a valid checksum and minimum timestamp |
| OP03 | Build discovery roots only from receipt/recorder IDs | Cannot close the independent candidate frontier |
| OP04 | Retain a completed old run and discover its later rerun on the next attempt page | Acquire its raw pages and count the relevant completion |
| OP05 | Use a capped creation range with two midpoint children | Pay the parent probe and both complete children. Count shared boundary rows in both wire queries |
| OP06 | Keep a one-second creation range above the result limit | Unclosed source_coverage, never truncation or zero |
| OP07 | Include empty first pages and an endpoint-required empty terminal page | Retain and pay all actual/required pages. Removing terminal evidence prevents closure |
| OP08 | Put one run exactly on two closed wire slice boundaries | Two paid wire occurrences, one deduplicated candidate |
| OP09 | Use two days with distinct captures and a population fence covering only the first | Clip independently. Second day has source_coverage. Do not charge whole-week discovery to both |
| OP10 | Retain a deleted/tombstoned run without independent irrelevance | Paid unresolved candidate. Empty response does not resolve it |
| OP11 | Return 403/404 for an independently discovered run or nested connection | Inaccessible source_coverage, not an empty closed population |
| OP12 | Include skipped, unstarted and cancelled raw rows with null starts | Keep all raw rows/pages. Request-record filtering does not reduce day or price scope |
| OP13 | Exchange a job ID and check-run ID, or assign a job to the latest instead of actual attempt | Reject contradictory joins or retain missing mapping as source_coverage |
| OP14 | Compare an exactly proven materialized layout, an evidenced finite maximum and an unbounded dynamic matrix | Exact count, labelled upper bound, source_coverage respectively |
| OP15 | Select a layout from another workload revision/event | No valid source/materialization match |
| OP16 | Rerun all_jobs with raw copied/executed metadata in the source | Recompute the actual policy's full selected raw set, without dropping resource rows |
| OP17 | Rerun failed_and_dependents through a two-edge dependency chain | Re-execute the full transitive closure. Missing an edge gives source_coverage |
| OP18 | Retain a copied resource pointing through two earlier attempts to one execution | Price all resource rows, count one originating completion. Equal names alone fail |
| OP19 | Supply two arrival copies with different time translations, then substitute baseline × 10 | Independently sourced two-copy derivation passes synthetically. Multiplier substitution fails |
| OP20 | Use independent cron and once-at-recorded-time events, including simultaneous distinct firings | Preserve sourced calendar multiplicity. No target-arrival duplication |
| OP21 | Add a workflow-chain child and a simulated queue event | Derive the child once per replayed parent and the queue event only from simulator state |
| OP22 | Supply finite carry-in slots with source placement, then remove bound or placement proof | Checked finite mapping, then source_coverage. Slot count alone grants no authority |
| OP23 | Remove a time map or make its offset contradict retained anchors | Missing map gives source_coverage. Contradictory supplied mapping is invalid |
| OP24 | Resume an unfinished opening inventory item and a legacy window, with prior baseline pages already read | Preserve each full original item/rule and no historical-page credit. Keep the legacy pre-simulation source_coverage rule. Both views reuse one acquisition and still require independent receipt/journal proofs |

Real captured payloads must satisfy the same closed schema and source predicates. Their actual own-token provenance, history completeness, layout equality, paid calls and service remain separate observations. No test, capture, network experiment or implementation validation is claimed by this appendix.


## Candidate v2 observation contract

`observations/opening.json` is the machine-readable registry for this appendix.
Each table row below gives the complete value schema, unit and deterministic computation.
Resolve common-schema references from this local catalogue only.
All object properties are required and all objects are closed.
Null is legal only where the schema explicitly permits it.

The `predicate-scope` input defines each row's selected scope.
Source IDs in the table are document IDs from that scope, not names from the expected output.
Raw wire row order and copy-chain path order remain meaningful.
All sets use the canonical ordering above.
Offset arrays follow copy-identity order rather than numeric offset order.
The executor computes the registered values from inputs before comparing the expected object.

The shared `r5_credit` is false for every derived semantic case.
`source_population_count` counts the independently derived population selected by the predicate.
OP02–OP04 and OP10 count distinct source candidates.
OP19 counts independently joined ready/workload copies, including known copies whose witnesses are missing.
OP20 counts calendar firings plus independent recorded events.
OP21 counts the selected child or simulated queue events.
OP22 counts independently finite carry slots.
`demand_core_requests` counts modeled REST requests before charge.
`primary_core` applies the explicit controlled charge to that count.
Neither quantity is a measured production price.

| Observation | Closed value schema | Unit | Exact computation and authority |
| --- | --- | --- | --- |
| `opening_arrival_copy_multiplier_applied` | `{"type":"boolean"}` | boolean | OP20 and S10: whether the selected event derivation applies arrival_copy multiplicity. The selected once_at_recorded_time calendar/manual classes are independent of arrivals and compute false. |
| `opening_attempt_pages` | `{"type":"integer","minimum":0}` | attempt-list pages | OP04 and S4/S6: sum the retained successful pages of the selected run attempt traversal, including later attempt pages. |
| `opening_baseline_queue_count_used` | `{"type":"boolean"}` | boolean | OP21 and S10: whether the target queue event derivation uses recorded_baseline_queue_count. The con-v42 simulated_queue rule selects only replay-created state transitions and computes false. |
| `opening_calendar_firings` | `{"type":"integer","minimum":0}` | calendar firings | OP20 and S10/con-v42 cron expansion: independently expand each distinct pinned UTC cron string over source_calendar_day; count pairs of exact cron string and UTC instant, not distinct instants. |
| `opening_carry_finite_count` | `{"type":"integer","minimum":0}` | finite carry slots | OP22 and S10: enumerate the literal finite_bound.allowed_slots, verify their independently justified maximum and count the complete unique set; finite_slot_count alone supplies no authority. |
| `opening_carry_placements` | `{"type":"array","items":{"type":"object","properties":{"slot":{"type":"string","minLength":1},"created_at":{"$ref":"common.schema.json#/$defs/UtcTimestamp"}},"required":["slot","created_at"],"additionalProperties":false}}` | carry slot placements | OP22 and S10: join each independently finite carry slot to its retained source-backed replay created_at; emit {slot,created_at} rows in slot byte order, preserving each pre-simulation instant. |
| `opening_carry_slots` | `{"type":"array","items":{"type":"string","minLength":1},"uniqueItems":true}` | finite carry slot identities | OP22 and S10: independently enumerate finite_bound.allowed_slots and compare each to the opening/workload placement relation; emit slot identities in byte order. |
| `opening_child_requests` | `{"type":"integer","minimum":0}` | physical REST requests | OP05 and con-v42 CountRule creation_ranges: sum the actual retained physical page requests of the two child leaf traversals linked by split_children and parent_traversal_id. Reused first leaf probes count once. |
| `opening_child_wire_occurrences` | `{"type":"integer","minimum":0}` | wire rows | OP05 and S4/S5: sum raw row lengths on the two uncapped child leaves before deduplicating their shared closed midpoint row. |
| `opening_copied_rows` | `{"type":"integer","minimum":0}` | raw resource rows | OP12/OP16 and S7: count retained raw resource rows whose source-bound kind is copied, before completion-day or request-record filtering. |
| `opening_copy_identities` | `{"type":"array","items":{"type":"string","minLength":1},"uniqueItems":true}` | arrival copy identities | OP19 and S10: independently join ready-arrival PR identity, final head, ready instant and seed provenance to workload copies. Emit the complete copy_identity set in byte order, comparing set equality with CopyWitness rows. |
| `opening_copy_offsets_ns` | `{"type":"array","items":{"type":"string","pattern":"^(0\|-?[1-9][0-9]*)$"}}` | signed integer nanoseconds | OP19 and S3/S10: in opening_copy_identities order, subtract each retained source_ready_at from replay_ready_at using exact nanoseconds and check the associated TimeMap and workload relation. Each result must fit signed INT64. |
| `opening_day_completed_attempts` | `{"type":"integer","minimum":0}` | completed run attempts | OP04/OP12 and con-v42 "Independent population and completion membership": translate source attempt completions using their proved time map; count distinct (source_run_id,attempt) completions in the half-open operation_input completion-day interval. A null parent completion contributes zero. |
| `opening_day_originating_jobs` | `{"type":"integer","minimum":0}` | originating job executions | OP04/OP12 and S7/S9: follow each raw copied resource to its originating execution, deduplicate by full source execution identity, translate its completion and count those in the half-open operation_input completion-day interval. |
| `opening_deduplicated_candidates` | `{"type":"integer","minimum":0}` | source run identities | OP05/OP08 and S5: cardinality of the distinct run ID union of the selected closed leaf/root response rows after wire pricing. |
| `opening_dependency_edges` | `{"type":"array","items":{"type":"array","prefixItems":[{"type":"string","minLength":1},{"type":"string","minLength":1}],"items":false,"minItems":2,"maxItems":2},"uniqueItems":true}` | dependency edges | OP17 and S9: project the source-proven dependency graph to ordered [prerequisite.job_key,dependent.job_key] pairs, sort by both job-key byte strings and remove duplicates. This selected fixture has one unambiguous matrix/ordinal per job key. |
| `opening_derived_children` | `{"type":"integer","minimum":0}` | workflow-chain events | OP21 and S10: join each retained replayed parent-copy completion to the pinned workflow_chain_rule and emit its one child; count those children once per parent-copy completion. |
| `opening_executed_rows` | `{"type":"integer","minimum":0}` | raw resource rows | OP12/OP16 and S7: count retained raw resource rows whose source-bound kind is executed, before completion-day or request-record filtering. |
| `opening_execution_closure` | `{"type":"array","items":{"type":"string","minLength":1},"uniqueItems":true}` | rerun job keys | OP17 and S9: start with the independently bound failed JobKeys, compute the transitive dependent closure over retained pinned edges, then project to the fixture-unique job_key strings sorted by bytes. |
| `opening_failed_job_keys` | `{"type":"array","items":{"type":"string","minLength":1},"uniqueItems":true}` | failed job keys | OP17 and S9: project the source-proven actual rerun failed set to job_key strings, sorted by bytes. This selected fixture has one unambiguous JobKey for each job_key. |
| `opening_full_original_item_preserved` | `{"type":"boolean"}` | boolean | OP24 and S11: recompute the original item projection after removing only the reference fields specified in the Population projection section; compare the complete retained requesting/state projection and UnfinishedItem.item_projection_digest, including selector, source, rule, read mode and release. |
| `opening_historical_page_credit` | `{"type":"integer","minimum":0}` | target-load page requests | OP24 and con-v42 "Private items and release": the historical-page deduction from the original full target-load traversal is exactly zero. Never subtract state.prior_baseline_pages_read or replace the original rule with remaining baseline work. |
| `opening_independent_recorded_events` | `{"type":"integer","minimum":0}` | recorded events | OP20 and S10: count distinct retained non-calendar once_at_recorded_time source_id/source_event_id pairs once each, without arrival-copy multiplication. |
| `opening_item_capture_coverage` | `{"type":"array","items":{"type":"object","properties":{"item_id":{"type":"string","pattern":"^item-[0-9]{1,6}$"},"capture_at":{"$ref":"common.schema.json#/$defs/UtcTimestamp"},"source_covered":{"type":"boolean"}},"required":["item_id","capture_at","source_covered"],"additionalProperties":false}}` | item capture results | OP09 and S5: for each supplied inventory item in item ID order, compute capture_at = inventory.day.end + 24h. source_covered is true exactly when the independently bound population fence and mapped source interval cover that full capture; compare each item independently. |
| `opening_layout_count_basis` | `{"enum":["exact","upper_bound"]}` | layout count basis | OP14 and S8: derive exact only from complete source materialization, or upper_bound from independently expanded finite workflow/input dimensions for the selected layouts. Every selected layout must agree. |
| `opening_layout_finite_maximum` | `{"type":"integer","minimum":0}` | potential raw slots per attempt | OP14 and S8: multiply the independently retained number of literal jobs by every finite allowed input/matrix dimension, retaining all potential slots. Recompute the product rather than trusting maximum_raw_slots. |
| `opening_layout_raw_slots` | `{"type":"integer","minimum":0}` | raw slots per attempt | OP14 and S8: expand the selected workflow literal jobs and matrix/input dimensions, then count the complete logical raw slots in each selected exact layout; all selected layouts must have the same count. |
| `opening_merge_count` | `{"type":"integer","minimum":0}` | merges | OP24 and S11: the complete original legacy after_change rule retains window.merge_count (100), not the number of already-read baseline pages or a fixed-cost replacement. |
| `opening_observed_execution_credit` | `{"type":"boolean"}` | boolean | OP14 and S8: true only if the selected slot evidence establishes actual executions. An upper-bound layout of potential slots with null production identities/times computes false, even when separate exemplar source rows exist. |
| `opening_origin_attempt_chain` | `{"type":"array","items":{"type":"integer","minimum":1}}` | attempt chain | OP18 and S9: start at the latest selected copied resource in chain.resource_observations and follow full earlier CopyOrigin JobKeys until the originating execution. Emit traversed attempts from newest to origin; path order is not sorted. |
| `opening_original_selector` | `{"enum":["after_change","explicit_interval","worst_100_merges","worst_interval"]}` | legacy window selector | OP24 and S11: retain the original legacy window.selector selected by the independently retained requesting/state item projection. |
| `opening_originating_executions` | `{"type":"integer","minimum":0}` | originating job executions | OP12/OP16/OP18 and S7/S9: follow copied origins to earlier actual executions and count distinct originating execution identities in the selected source scope; OP18 selects only chain.resource_observations. |
| `opening_parent_completions` | `{"type":"integer","minimum":0}` | parent-copy completions | OP21 and S10: count the distinct parent copy identities with independently retained completion instants in chain_event.parent_copy_completions. |
| `opening_parent_probe_requests` | `{"type":"integer","minimum":0}` | physical REST requests | OP05 and S4: count retained physical internal-node probes with total_count > result_limit and the required two linked children; each physical probe counts once. |
| `opening_prior_baseline_pages` | `{"type":"integer","minimum":0}` | baseline page requests | OP24 and S11: read the independently retained unfinished-work state prior_baseline_pages_read as past baseline progress; keep it separate from zero target-load historical-page credit. |
| `opening_raw_resource_rows` | `{"type":"integer","minimum":0}` | raw resource rows | OP04/OP12/OP16 and S7: count every retained raw job row in the selected source connections before filtering or deduplication. OP18 selects chain.resource_observations, so its three attempt-resource occurrences count separately. |
| `opening_retained_physical_pages` | `{"type":"integer","minimum":0}` | physical REST page requests | OP07 and S4: in the explicitly selected arithmetic-scope traversal_ids, count retained successful required page requests including the endpoint-required empty terminal page; each observed physical request identity counts once. |
| `opening_root_row_counts` | `{"type":"array","items":{"type":"integer","minimum":0}}` | wire rows per root | OP08 and S5: enumerate the selected clipped discovery roots in replay range order and count their raw wire membership before deduplication, preserving closed versus half-open bounds. |
| `opening_second_attempt_executions` | `{"type":"integer","minimum":0}` | raw executed rows | OP16 and S9: apply the retained all_jobs action to attempt 2 and count its raw rows with kind executed; skipped or unstarted resources stay rows but do not count as executions. |
| `opening_second_attempt_raw_rows` | `{"type":"integer","minimum":0}` | raw resource rows | OP16/OP17 and S9: count every raw resource row of the selected second attempt before filtering, including copied/skipped/unstarted rows. |
| `opening_selector_day` | `{"$ref":"common.schema.json#/$defs/Interval"}` | half-open UTC day | OP24 and S11: retain exactly the original inventory.day interval from the bound original item; do not change its selector to remaining baseline work. |
| `opening_simulator_queue_events` | `{"type":"integer","minimum":0}` | queue events | OP21 and S10: independently apply queue.queue_event_rule to simulator state_transitions and count only matching waiting-to-running transitions times their retained events_per_transition; removals emit none. |
| `opening_simultaneous_firings` | `{"type":"integer","minimum":0}` | calendar firings | OP20 and S10: group independently expanded calendar firings by UTC instant and sum the multiplicities of groups with more than one distinct cron string. Do not merge them into one firing. |
| `opening_skipped_rows` | `{"type":"integer","minimum":0}` | raw resource rows | OP12/OP16 and S7: count retained raw resource rows whose source-bound kind is skipped, before completion-day or request-record filtering. |
| `opening_source_run_id` | `{"type":"string","pattern":"^[1-9][0-9]*$"}` | source run identity | OP04/OP10 and S6: the unique retained candidate source_run_id in the selected one-run scope. Deletion does not remove that identity. |
| `opening_sourced_copies` | `{"type":"integer","minimum":0}` | arrival copies | OP19 and S10: count independently joined ready/workload copies even when CopyWitness rows are absent; a baseline multiplier supplies no additional member. |
| `opening_split_midpoint` | `{"$ref":"common.schema.json#/$defs/UtcTimestamp"}` | UTC instant | OP05 and S4: floor the midpoint of the retained parent source-wire endpoints to an integer UTC second, then translate through its proved TimeMap to replay UTC. |
| `opening_supplied_source_job_rows` | `{"type":"integer","minimum":0}` | mapped raw source rows | OP12 and S7: count supplied SourceJob entries in the selected raw membership scope; compare them with opening_raw_resource_rows before request-record filtering. |
| `opening_terminal_rows` | `{"type":"integer","minimum":0}` | raw wire rows | OP07 and S4: sum raw response row lengths of the source-proven successful terminal pages in arithmetic-scope traversal_ids. A required read-until-empty terminal page has zero rows. |
| `opening_tombstone` | `{"type":"boolean"}` | boolean | OP10 and S6: the retained selected population opening row is a tombstone; derive the boolean from the bound tombstone/deletion source, never from an empty 404 body. |
| `opening_unstarted_rows` | `{"type":"integer","minimum":0}` | raw resource rows | OP12/OP16 and S7: count retained raw resource rows whose source-bound kind is unstarted, before completion-day or request-record filtering. |
| `opening_unsupported_baseline_product` | `{"type":"integer","minimum":0}` | claimed target instances | OP19 and con-v42 "Closed population input and target derivation": multiply retained substitution.baseline_runs by substitution.multiplier. This records the rejected competing count, not accepted target membership. |
| `opening_wire_occurrences` | `{"type":"integer","minimum":0}` | wire rows | OP08 and S5: sum opening_root_row_counts; each overlap returned by a distinct query remains a separate wire occurrence. |

### Paired semantic positives and repaired controls

The original 53 case IDs remain present.
Cases 12, 24, 33 and 43 remain field-schema cases with no semantic outputs.
Their new semantic counterparts have no declared source gap.
All values below are derived known answers, not results from a semantic executor.

| OP row | Structural case | Gap-free semantic case | Hand-derived answer |
| --- | --- | --- | --- |
| OP07 | `c42-opening-format-12-empty-terminal` | `c42-opening-format-54-empty-terminal-semantic` | One two-row page plus its required empty terminal page costs two REST requests. The terminal row count is zero |
| OP14 | `c42-opening-format-24-finite-maximum` | `c42-opening-format-55-finite-maximum-semantic` | Five literal jobs × one OS × one variant gives five potential slots. The basis is upper_bound, with no observed-execution credit |
| OP19 | `c42-opening-format-33-two-copies` | `c42-opening-format-56-two-copies-semantic` | The two independently joined copies have offsets 2764800000000000 and 2786400000000000 ns. Both source intervals have complete translations |
| OP24 | `c42-opening-format-43-unfinished-inventory` | `c42-opening-format-57-unfinished-inventory-semantic` | Preserve the original February 1–2 day, original rule and requesting source. Seven prior baseline pages give zero historical credit. Its February 3 release precedes the February 4 opening |

Case 9 retains the paid parent probe and both children in the opening traversal tree.
The plan, endpoint template, split source and traversal use result_limit 2.
The closed parent has total_count 3.
Each child returns two rows and closes after one request.
The shared midpoint is 2026-02-02T00:00:00Z in replay time.
Thus the parent costs one request, the children cost two, four child wire occurrences deduplicate to three candidates.
The raw parent retains its original workflow, event, revision and availability fields.
Those unrelated candidate joins remain valid.

Case 10's retained source uses total_count 1001 and result_limit 1000.
Its description now matches those facts.
Its added range and traversal fields now have direct source bindings.
Its one-second interval still cannot split with progress.
Cases 14, 15 and 31 use the retained query's page size 2 in their arithmetic adapters.
Their known request totals do not change.

### Negative isolation

Each negative below selects one predicate.
A missing field's dependent unknowns belong to that same predicate.
No case depends on an unrelated stale reference or file digest.
The table records source review of the mutations, not a semantic execution pass.

| Case suffix | Single changed predicate |
| --- | --- |
| 02, 03 | One unknown root member, or one duplicate JSON key, respectively |
| 04 | Retained raw source bytes are unavailable |
| 05 | Independent B0 evidence is unavailable |
| 06 | Receipts/recorder rows replace independent candidate authority |
| 08 | The later required attempt page is absent |
| 10 | The required one-second discovery interval remains capped |
| 13 | The terminal-condition mapping is absent |
| 16 | Only item-2's capture fence is uncovered |
| 17 | A retained deleted candidate lacks independent irrelevance proof |
| 18, 19 | One required nested connection returns 403 or 404, respectively |
| 21 | One raw resource's job/check identities are exchanged |
| 22 | One raw resource is assigned to the latest rather than actual attempt. Its source-job order is now canonical |
| 25 | The dynamic matrix has no independent finite materialization bound |
| 26, 27 | The selected layout contradicts its source revision or event, respectively |
| 30 | One dependency edge lacks source bindings |
| 32 | The copied resource's origin lacks source bindings |
| 34 | Only arrival-copy witness/scaling evidence is absent. Both copy-specific source intervals now close |
| 39 | The independently finite carry bound is absent |
| 40 | Only carry-b's placement is unavailable |
| 41 | The required time translation is unavailable |
| 42 | One supplied offset contradicts its retained anchors by one nanosecond |
| 44 | The unchanged legacy window begins before simulation_from |
| 45 | Only the unfinished-item projection checksum is substituted. Its baseline is now valid semantic case 57, not the independently failing legacy case |
| 46 | One creation traversal supplies an incompatible run scope |
| 47 | Only the selected Document.bytes_digest contradicts retained bytes |
| 48 | Only population_projection_digest contradicts the exact projection |
| 49 | Explicit actual artifact/run provenance is absent. Its pod-only scope creates no source-reader authority |
| 50 | The selected layout payloads are absent |
| 51 | The selected materialization mappings are absent |
| 52 | Only the copied resource row is removed from supplied source_jobs. All ten raw wire rows remain |
| 53 | Actual rerun-action and failed-set bindings are absent |

Every file descriptor and EvidenceRef binds the exact retained bytes.
Cases 45, 47 and 48 retain only their deliberately wrong semantic comparison checksum.
Case 3 retains its original duplicate-key bytes.
No runtime, source-completeness, equality, measured-price, service or R5 pass is claimed.
