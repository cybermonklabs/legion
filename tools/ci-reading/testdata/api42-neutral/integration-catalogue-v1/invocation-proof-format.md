# Private invocation proof format, revision 1

This appendix defines the private source-to-invocation payload required by API42. It does not change an API42 outer type.

- File: `invocation-proof.schema.json`.
- Schema ID: `https://schemas.example.invalid/legion/api42/integration/v1/invocation-proof.schema.json`.
- Payload header: `schema_id` equals that ID. `schema_revision` is the JSON integer `1`.
- Schema language: JSON Schema draft 2020-12. Relative references resolve against the fixed local catalogue, not a network service.
- Governing source: `../v47/reviewed/con-v42.md`, Background manifest, Closed population input, Invocation matching and proof ownership, Control ownership, and Independent not_released validation.
- Approved checks: `../v48/verif47-body.md`, `c-inventory-protocol`.
- Publication authority: [the architect's format ruling](https://dispatch.internal.example/issues/ACME-1012/comments/d5d22750-5617-538d-8a33-e65055fc4446).

The schema defines structure now. A later captured payload supplies source evidence. Neither a schema pass nor a digest proves execution, completeness, ownership, absence of calls, price, or service.

## Supplier, readers, and publication

| Supplier or reader | Exact responsibility |
| --- | --- |
| ACME-1012's private manifest producer | Supplies this payload from independently retained source inputs and own-token reading artifacts. Builds the association and reconciles attempts and calls. Supplies missing evidence as nulls and gaps. |
| ACME-1012's shared reader, delivered through S2b | Supplies the existing own-token run/attempt inventory, recorder observations, census sources, and retained artifact bytes. This appendix adds no collector. |
| Producer's `c-inventory-protocol` validator | Checks every structural and semantic predicate below before a priced or served claim. Repeats source joins from the retained bytes. |
| Pod accepting production credit | Checks artifact provenance and actual repository/workflow/run/attempt binding. Checks actual attempt start and independent no-call evidence where required. Reads no job log or GitHub population. |
| ACME-1016's offline replay | Checks closed inputs, frozen source/event joins, calendar releases, multiplicity, finite slot declarations, row/control ownership, and previously validated report/assignment joins. Performs no live API or log read. |
| ACME-1012's architect | Reviews and publishes this schema and appendix in the issue's fixed-version `api42-integration-catalogue` bundle. The published catalogue supplies actual artifact IDs, decimal-string versions, and digests. |

The bundle contains this schema, this appendix, `common.schema.json`, and the separately owned conformance wrapper and cases. Upload is not part of this format assignment. No unpublished artifact ID or version is invented here. Consumers pin the architect-published bundle version and its member digests. A format change requires a new reviewed catalogue version. It must not silently reinterpret revision 1.

Real captured invocation payloads and their raw source files use separate fixed-version private EvidenceRefs. `reader_schedule.evidence_ref` and each relevant `reader_invocations[].evidence_ref` pin the proof and its retained sources. They may use the same immutable reference. The existing population `coverage_ref` may also pin it. These remain the existing outer members.

## Concrete shape and cardinality

The schema contains 18 required root fields and 32 local definitions. There are 24 closed object shapes, including the root. They contain 132 required field occurrences, excluding reused common types. Every declared field is required. Nullable fields require explicit nulls. Arrays have no arbitrary size cap. Their semantic cardinalities follow below.

In these tables, `Source?` means `SourceBytes` or null. `Text` is a non-empty string. IDs use the common canonical positive decimal string where specified. `Timestamp` uses the common UTC RFC 3339 type. `Digest` is `sha256:` plus 64 lowercase hexadecimal digits. `Commit` is a full 40-character lowercase commit. No timestamp denotes a replay instant unless the table says so.

### Root fields

| Field | Type and meaning |
| --- | --- |
| `schema_id` | The schema ID constant above. |
| `schema_revision` | Integer constant `1`. |
| `evidence_kind` | `derived_synthetic` or `captured`. This label grants no evidence credit. |
| `producer_revision` | Commit of the private producer, equal to the bound population's producer revision. |
| `subject` | Closed 8-field `Subject` below. |
| `population_projection_digest` | Digest of the exact non-reference projection defined below. |
| `source_manifest` | Source? selecting the frozen event-source manifest used by the replay. |
| `workflow_source` | Source? selecting the exact workflow bytes at `subject.source_revision`. |
| `roster_sources` | Array of retained independent request/run roster sources. Includes seeds, manual requests, resends, reruns, and continuation sources. Empty does not prove an empty roster. |
| `mapping_sources` | Array of retained source-to-replay time/identity mapping sources. They bind the source manifest to this subject. |
| `bound_groups` | Array of `BoundGroup`. Contains every declared finite extra-invocation class. |
| `associations` | Array of `Association`. Exactly one per supplied `reader_invocations` row. Missing required rows remain a semantic failure. |
| `observation_scope` | Closed source-domain scope and independent closure evidence. |
| `attempt_sources` | Retained independent attempt-discovery and attempt-identity bytes. Includes unfinished and unreported attempts. |
| `call_sources` | Retained independent call/process census and recorder bytes, including control tails. |
| `observed_attempts` | Every independently observed attempt in the reconciled scope, once. Not the set of successful reports. |
| `observed_calls` | Every observed physical API request in that scope, once. Missing sources prevent completeness. |
| `gaps` | Array of explicit missing-evidence records. Validators derive missing gaps too. An empty array is not a complete flag. |

`Subject` has exactly `{repository_id,repository_name,default_branch,workflow_path,source_revision,week,simulation_from,covered_through}`. `repository_id` is `DecimalId`. `repository_name` is `owner/repo`. The branch is Text. `workflow_path` matches `.github/workflows/<file>.yaml` or `.yml`. `source_revision` is Commit. `week` is the common half-open replay Interval. The final two fields are replay Timestamps from the bound population.

### Independently retained bytes

`SourceBytes` has exactly six members:

| Field | Type and meaning |
| --- | --- |
| `evidence_ref` | Existing common `EvidenceRef`, unchanged. |
| `file_index` | Non-negative integer selecting `evidence_ref.files`, with zero as the first position. |
| `member` | Common source-free relative `MemberName`, or null for the referenced file itself. |
| `digest` | SHA-256 of the entire selected member's raw bytes, before any record selection. For null `member`, it equals the selected file digest. |
| `selector` | One of the three closed selectors below. |
| `origin` | `ArtifactOrigin`, or null for a non-run source or missing run provenance. Missing provenance cannot support an actual-run claim. |

Selectors are exactly `{kind:"whole"}`, `{kind:"json_pointer",pointer}`, or `{kind:"lines",first,last}`. A pointer is an RFC 6901 JSON Pointer. Empty pointer selects the document root. Line numbers are positive integers, inclusive. Line counting uses LF boundaries in the raw UTF-8 member. A final unterminated line counts. `first <= last` and every selected line must exist. Selectors do not change `digest`. JSON sources must parse without duplicate keys. Text selectors never authorize executing source content.

`ArtifactOrigin` has exactly eight members:

| Field | Type and meaning |
| --- | --- |
| `repository_id` | DecimalId of the source artifact's repository. |
| `workflow_path` | WorkflowPath that produced the artifact. |
| `source_revision` | Commit independently bound to that producing attempt. |
| `artifact_name` | Text, the existing artifact's actual name. Not an identity authority alone. |
| `artifact_id` | DecimalId of the actual immutable GitHub artifact identity. |
| `artifact_created_at` | Timestamp from retained artifact metadata. |
| `artifact_expires_at` | Timestamp or null when unavailable. Null does not establish retention or availability. |
| `bound_member` | Existing common `BoundArtifactMember`, exactly `{payload:{run_id,run_attempt,member},digest}`. |

For an origin, `SourceBytes.member` is non-null and equals `bound_member.payload.member`. Both member digests are equal. The retained EvidenceRef file contains those exact bytes. The artifact provenance binds its repository, workflow, source revision, run, attempt, artifact ID, name, and member. The producing run may differ from the observed predecessor whose evidence it acquired. The selected raw record must identify that predecessor independently. Never infer the target attempt from the artifact producer alone.

A bare workflow source may use `origin:null`. Its immutable commit/source mapping must still prove the exact workflow path, revision, cron strings, and UTC semantics. A raw source reference may not select this proof, its containing population, or another assertion of this same relation as independent evidence.

### Finite extra slots

`BoundGroup` is exactly `{bound_id,extra_class,maximum_slots,count_evidence,slots}`:

- `bound_id` is Text, unique across the proof.
- `extra_class` is `rerun`, `resend`, `manual`, `continuation`, or `other`. `other` needs explicit source-backed class semantics.
- `maximum_slots` is a non-negative integer, or null when unproved. It is the group's total maximum additional invocations.
- `count_evidence` is Source?. It proves the finite maximum, the source class, its scope, and why other groups do not count the same opportunities.
- `slots` is an array of `BoundSlot`, in numeric ordinal order.

`BoundSlot` is exactly `{slot_id,ordinal,release_at,count_evidence,release_evidence,consumed_by}`:

- `slot_id` is Text, unique within its group.
- `ordinal` is a non-negative integer. For a proven maximum `M`, slots have exactly ordinals `0..M-1`.
- `release_at` is a replay Timestamp, or null when unproved.
- `count_evidence` is Source?. It independently joins this ordinal to the group's finite maximum and source class.
- `release_evidence` is Source?. It independently proves this slot's exact release, including any source-to-replay mapping.
- `consumed_by` is `AttemptKey` or null. Null means no attempt is bound, not that execution was impossible.

Each slot requires both count and release proof. The same retained source may prove both only when its selected bytes actually establish both predicates. A maximum count does not prove a release distribution. A possible release interval does not prove one exact release. Do not use a guessed run start, `week.start`, earliest possible release, or observed completion as a substitute. Missing slot times stay null. Such slots cannot produce priced or served roster credit.

`AttemptKey` is exactly `{repository_id,workflow_path,run_id,run_attempt}`. Repository and run IDs are DecimalId. The workflow is WorkflowPath. The attempt is a positive JSON integer, as in common `RunAttempt`. Every slot consumes at most one actual attempt. Every actual attempt consumes at most one slot or exact source association.

### Association rows

`Association` has exactly nine fields:

| Field | Type and meaning |
| --- | --- |
| `invocation_key` | Text. Opaque producer-selected key, copied exactly from the population. |
| `release_at` | Replay Timestamp, copied exactly from that population row and independently checked. |
| `control_item_id` | Text, the unique dispatch/control demand owner. |
| `count_basis` | `exact` or `upper_bound`, equal to the population row. |
| `source` | One of the three source shapes below, or explicit null when unproved. |
| `source_evidence` | Source? establishing this source occurrence and its association, not merely repeating the asserted row. |
| `release_evidence` | Source? proving source availability and the release mapping. Cron may select the same workflow bytes as `source_evidence`. |
| `carry_in_evidence` | Source? proving unfinished control work before `week.start`. Null is required for non-carry-in rows. |
| `actual_attempt` | AttemptKey or null. Null does not claim a calendar firing executed or did not execute. |

The three `source` shapes are closed:

1. Cron: `{kind:"cron",cron,at}`. `cron` is the exact pinned five-field string. `at` is its UTC calendar firing instant in replay time.
2. Event: `{kind,source_id,source_event_id}`. `kind` is `seed` or `manual`. Both IDs are Text from the frozen source manifest and request roster.
3. Bound slot: `{kind:"bound_slot",bound_id,slot_id}`. Both IDs are Text selecting one declared slot.

A cron row identifies a calendar opportunity, not an actual attempt. Distinct cron strings firing simultaneously require distinct rows. An independently recorded schedule event for that firing is reconciliation evidence, not a second source invocation. Event identity is the pair `(source_id,source_event_id)`, across both seed and manual lists.

### Observation scope and attempts

`ObservationScope` is exactly `{interval,captured_at,historical_boundary,closure_sources}`. `interval` is a common half-open source-domain Interval. `captured_at` is a source Timestamp at or after its end. `historical_boundary` is Source?. `closure_sources` is an array of SourceBytes proving discovery and traversal exhaustion at that fixed scope. These are not the acquisition journal's first-verifier census fields. This private relation consumes that existing evidence and does not redefine it.

The scope covers every source attempt that can correspond to an eligible invocation or contribute its observed calls. It includes required carry-in, pre-root unreported attempts, and old run IDs rerun during the interval. An overlapping attempt's relevant calls cannot disappear because it started before the interval. Independent mapping evidence relates this source scope to the replay week. Neither `simulation_from` nor the current root run ID proves the historical boundary.

`ObservedIdentity` is exactly `{repository_id,repository_name,workflow_path,source_revision,head_branch,event_name,run_id,run_attempt,run_started_at}`. The first, third, seventh, and eighth fields form AttemptKey. Name uses `owner/repo`. Commit, branch, event name, and actual attempt-scoped start may be null when unavailable. A non-null `run_started_at` means the actual attempt's independently acquired GitHub `run_started_at`. It never means the run's original `created_at`.

`ObservedAttempt` has exactly eleven fields:

| Field | Type and meaning |
| --- | --- |
| `identity` | ObservedIdentity, including explicit unknowns. |
| `invocation_key` | Text or null. Null explicitly represents an unowned observed attempt. |
| `path_kind` | `seeded`, `operational_inventory_day`, `capture`, `no_part`, or `unknown`. A private description of the observed code path, not a new public mode marker. |
| `continues` | Common RunAttempt or null, with positive integer run_attempt. Does not create another invocation for this same attempt. |
| `part_digest` | Digest or null. Reusing a part does not reuse an invocation's allowance. |
| `identity_evidence` | Source? selecting independent run/attempt metadata for this target identity. |
| `attempt_close_evidence` | Source? proving the actual target attempt's terminal boundary, if established. |
| `call_fence` | Source Timestamp or null, the last independently reconciled call boundary. Not an asserted journal-complete flag. |
| `control_tail_evidence` | Source? accounting for work after report serialization and other final control calls through the claimed fence. |
| `paid_lower_bounds` | Per-budget PaidLowerBound array, recomputed from all known observed calls. |
| `unknown_reasons` | Existing common Reason array. Every unowned attempt includes `cost_unknown` with `item_id:null`. Missing call evidence remains cost_unknown even when zero calls are currently known. |

A missing expected actual attempt is not fabricated as an ObservedAttempt. The association retains `actual_attempt:null`. A missing or unclosed attempt census is an explicit gap and cost_unknown. A proven dropped calendar opportunity stays declared model demand, without an invented actual run.

### Calls, owners, and lower bounds

`BudgetIdentity` is exactly `{budget_owner_kind,budget_owner_id,rate_resource}`. Kind is `actions_repository`, `app_installation`, `anonymous_egress`, or `unknown`. Owner ID and rate resource are Text or null. Unknown attribution remains unknown. It does not move a call into another repository's spare budget.

`ObservedCall` is exactly `{request,at,budget,transport,owner,source,primary_units,primary_units_lower_bound}`:

- `request` is common ObservedRequestId: `{run_id,run_attempt,request}`. The final string is the API42 `job_instance_id/seq` identity.
- `at` is the actual source Timestamp or null.
- `budget` is BudgetIdentity.
- `transport` is `rest`, `graphql`, or `unknown`.
- `owner` is one of the three closed shapes below.
- `source` is Source? selecting an independent physical recorder observation.
- `primary_units` is a non-negative integer or null when unproved. GraphQL uses points, once.
- `primary_units_lower_bound` is a non-negative integer justified by retained observations. It equals `primary_units` when the latter is known.

Owners are exactly:

- `{kind:"control",invocation_key,control_item_id}`. Both nullable Text fields are non-null together for a validated model control owner. Both are null for run-owned actual control traffic without model ownership. The request identity still identifies its actual run/attempt.
- `{kind:"inventory",acquisition}`. `acquisition` reuses common Acquisition, including its execution/item/root identity.
- `{kind:"unowned"}`. Cost stays visible without ownership or service credit.

An operational run's control is run-owned, never charged to a day's item journal. A null control owner creates no model item or service. An unowned attempt or model relation still requires cost_unknown. Public operational reports and indexes gain no field from this private classification.

`PaidLowerBound` is exactly `{budget,raw_requests,rest_requests,primary_units,unknown_requests}`. The last four values are non-negative integers. `raw_requests` counts physical API requests. `rest_requests` counts REST physical requests, including free and failed requests. `primary_units` sums known per-resource units without adding GraphQL points twice. `unknown_requests` counts requests with unknown time, source, budget, transport, ownership, or price, once each. A known request with primary price null contributes its evidenced lower bound and one unknown request. Unknown total cardinality can remain unknown even if this array is empty.

## Exact bindings and absence of reference cycles

Let `J(x)` be RFC 8785 canonical UTF-8 JSON. Let `H(bytes)` be lowercase SHA-256 with the `sha256:` prefix. The bound population is `P`. Construct exactly this object, using the existing values without renaming or reordering arrays:

```text
I(P) = {
  schema_version: P.schema_version,
  producer_revision: P.producer_revision,
  repository_id: P.repository_id,
  simulation_from: P.simulation_from,
  covered_through: P.covered_through,
  reader_schedule: {
    workflow_path: P.reader_schedule.workflow_path,
    source_revision: P.reader_schedule.source_revision,
    cron: P.reader_schedule.cron,
    seeds: P.reader_schedule.seeds,
    manual_runs: P.reader_schedule.manual_runs
  },
  reader_invocations: [
    {invocation_key: r.invocation_key, release_at: r.release_at,
     control_item_id: r.control_item_id, count_basis: r.count_basis}
    for r in P.reader_invocations
  ]
}
```

`population_projection_digest = H(J(I(P)))`. This projection excludes `P.source_digest`, `P.coverage_ref`, `reader_schedule.evidence_ref`, and every invocation row's `evidence_ref`. It includes no proof reference, proof digest, containing EvidenceRef digest, or population digest. Thus the population may pin this proof without a reference cycle. This binds only the reader-related population projection. It does not certify opening layouts or other omitted population fields.

The normal API42 population `source_digest` remains unchanged and is computed after the private proof references are supplied. The normal containing EvidenceRef is also unchanged:

1. Each file `digest` hashes that retained file's exact bytes.
2. File `version` is a canonical positive decimal **string**, never a JSON integer.
3. EvidenceRef `digest = H(J(files))`, retaining the declared file order.
4. No proof member contains a digest of itself, its containing EvidenceRef, or the containing population.
5. Transitive SourceBytes resolve to independent retained bytes. Their provenance cannot depend on the assertion being checked.

A source selector joins a concrete raw record to the asserted IDs, release, scope, or call. It is not proof merely because its member digest matches. The validator checks the selected content and its independent provenance. Missing bytes produce UNKNOWN, not an empty source. A contradictory supplied digest is invalid evidence.

## Canonical ordering

Use UTF-8 byte order for Text values. Compare ID strings numerically where this section says numeric. Compare instants after UTC normalization, not by their original text. For source identity keys, normalize each timestamp to UTC. Remove trailing fractional zeroes and omit an all-zero fractional part. Retain every significant fractional digit. Calendar cron firings have integral-minute precision. Do not alter the population's original timestamp spelling when computing `I(P)`.

- A cron source key is `["cron",cron,normalized_at]`.
- A seed or manual key is `[kind,source_id,source_event_id]`.
- A slot key is `["bound_slot",bound_id,slot_id]`.
- An unknown source key is `["unknown",invocation_key]`.
- Sort associations by the UTF-8 bytes of `J(source_key)`, then invocation_key. Population invocation rows follow that same relation order.
- Preserve pinned workflow cron order in `I(P)`. Reject duplicate exact cron strings. Order seed/manual rows by their source ID pair.
- Sort bound groups by bound_id and their slots by numeric ordinal.
- Sort observed attempts by numeric repository_id, workflow_path, numeric run_id, then numeric run_attempt.
- Sort calls by numeric run_id, numeric run_attempt, job_instance_id bytes, then numeric sequence extracted from request. Sequence is not sorted as text.
- Sort lower-bound budgets by owner kind, owner ID, then resource as UTF-8 bytes, null first.
- Sort Reason arrays by code then item_id, null first, without duplicates.
- Sort gaps by `J([code,kind,invocation_key,item_id,attempt,request])`, with JSON null retained. Reject duplicate gap identities.
- Sort root source arrays and `closure_sources` by `J([evidence_ref.digest,file_index,member,selector])`, without duplicates. Retain each EvidenceRef's own files order.

## Semantic validation predicates

The schema checks closed shapes and primitive types only. All predicates below are REQUIRED. An asserted reason or gap does not replace validation. The validator also detects omitted required rows and omitted gaps.

| Predicate | Required check and outcome |
| --- | --- |
| IP-01 Strict decoding | Reject duplicate JSON keys, unknown members, wrong schema ID/revision, malformed common references, or malformed primitive values. Supplied contradictory bindings give demand_invalid. |
| IP-02 Immutable bytes | Recompute every EvidenceRef/files digest, source member digest, and bound-member digest. Check file_index and selectors. Missing bytes give source_coverage and cost_unknown where they affect costs. A supplied digest contradiction is invalid. |
| IP-03 Subject projection | Recompute `I(P)`. Compare the producer revision, repository ID, schedule path/revision, simulation bounds, and projection digest. A mismatch gives demand_invalid. |
| IP-04 Repository mapping | Independently bind repository_name/default_branch to repository_id. Match demand, population, reader callers, and the single operational workflow. Contradictory population identity gives demand_invalid. Capacity-stream/caller/workflow mismatches follow API42 reader_binding. Missing mapping gives source_coverage. |
| IP-05 Schedule source | Parse the retained pinned workflow bytes. Check the exact five-field UTC cron strings and workflow revision. Never execute workflow code to expand the calendar. Missing schedule proof gives cost_unknown. |
| IP-06 Source manifest | Verify the frozen manifest bytes and each source_id/source_event_id join. Recompute allowed copy, recorded-time, chain, queue, explicit-bound, and carry-in mappings from existing inputs. Missing mapping gives source_coverage and cost_unknown for the affected invocation. |
| IP-07 Request roster | Reconcile seeds/manual_runs against the complete retained request/run roster. Reject a pair repeated within either list or across both. A missing/unproved complete roster gives cost_unknown. |
| IP-08 Cron expansion | Expand every pinned string over the eligible week and source-proven unfinished carry-in. Firing identity is `(exact cron string, UTC instant)`. Duplicate exact cron strings give demand_invalid. Distinct strings at one instant retain multiplicity. |
| IP-09 Source uniqueness | One exact source occurrence has at most one association. A recorded schedule event cannot add another row for an expanded cron opportunity. Conflicting or duplicate source associations give demand_invalid. |
| IP-10 Roster cardinality | Match associations one-to-one with all supplied population invocation rows. Compare source-derived required occurrences and releases as multisets, not sets. A missing required occurrence or unproved association gives cost_unknown. Extra unsupported occurrences give cost_unknown unless a supplied contradiction independently gives demand_invalid. |
| IP-11 Opaque keys | Reject duplicate invocation_key values. Do not decode source identity from a key, part digest, timestamp, run ID, or array position. Conflicting supplied key associations give demand_invalid. |
| IP-12 Control ownership | Join both invocation_key and control_item_id to exactly one dispatch/control item of the same shared population. Reject unmatched or multiple owners, a row naming another/missing item, or unequal population refs with demand_invalid. |
| IP-13 Releases | Require equality between association release_at, population row release_at, and the independently derived source release. Require control release_at to be no earlier than the source-backed invocation availability, as API42 specifies. A contradictory supplied release gives demand_invalid. Unproved availability gives cost_unknown. |
| IP-14 Eligibility | Keep all in-week releases `[week.start,week.end)`, including the final partial grid hour. Require unfinished-work source proof for carry-in. Out-of-week declarations obey existing fixed-dispatch validation. No source timing grants another service hour or changes the 168-hour deadline. |
| IP-15 Carry-in | A release before week.start requires independent proof of unfinished control work. The original complete control selector/cost remains. Missing proof gives cost_unknown and source_coverage where mapping is missing. Do not substitute baseline remaining work. |
| IP-16 Exact opportunity | An exact association proves eligible source cardinality only. It does not prove that GitHub executed the opportunity. Keep delayed, replaced, or dropped model demand. No execution absence follows from actual_attempt:null. |
| IP-17 Bound maximum | Verify each non-null maximum_slots against independent finite-count source evidence. Require disjoint group scopes or explicit source-backed partitioning. A guessed/default maximum, unproved class, or unproved disjointness gives cost_unknown. |
| IP-18 Slot cardinality | A proven maximum M requires exactly M distinct slots with ordinals `0..M-1`. Reject duplicate bound/slot IDs, ordinals, or conflicting rows with demand_invalid. A null maximum remains explicitly unknown, not zero. |
| IP-19 Slot count source | Check each slot's selected count_evidence against its ordinal, group, source class, and finite bound. Merely copying the asserted maximum is not proof. Missing evidence gives cost_unknown. |
| IP-20 Slot release source | Verify each exact slot release independently, including release distribution and source-to-replay mapping. Null release or missing evidence gives cost_unknown. Contradictory supplied slot/association releases give demand_invalid. |
| IP-21 Count basis | A bound_slot association uses upper_bound. An exact cron/event association uses exact only with proved exact source cardinality. An upper_bound cron/event occurrence also needs independent finite-count proof in its source_evidence. A contradictory declared basis gives demand_invalid. An unproved basis gives cost_unknown. |
| IP-22 Slot consumption | At most one association selects each slot. consumed_by equals that association's actual_attempt, or both are null before execution is observed. Each observed attempt consumes one unused slot or one exact source occurrence, never both. Conflicting or multiple consumption gives demand_invalid. |
| IP-23 Extra attempts | An actual extra rerun, resend, manual request, or continuation needs an independent distinct source event or an unused proved slot. Otherwise retain the attempt with invocation_key:null, cost_unknown/item_id:null, and all known paid lower bounds. Never create an allowance from observed execution alone. |
| IP-24 One actual attempt | An association binds at most one AttemptKey. Reconcile both directions with observed_attempts.invocation_key. Two associations claiming one actual attempt, or a conflicting supplied join, give demand_invalid. Missing source/attempt binding gives cost_unknown. |
| IP-25 Attempt census | Independently prove observation_scope's boundary, fixed upper fence, coverage, complete pagination, and complete attempt discovery. Include pre-root failures, unreported/no-part/operational attempts, and old run IDs rerun inside scope. Missing, capped, truncated, deleted, or ambiguous sources give cost_unknown, not an empty census. |
| IP-26 Actual identity | Producer and pod verify every actual repository/workflow/run/attempt from own-token artifacts. Validate producer and target identities separately. Match expected source revision, branch, and event where credit requires them. Missing identity evidence gives source_coverage and cost_unknown where ownership is unknown. A contradictory supplied join is invalid. |
| IP-27 Path behavior | Source code and observed inputs establish path_kind, continuation, and part identity. Mode, capture, manual trigger, no-part exit, or part reuse creates no second invocation for one actual attempt. A scheduled seeded continuation remains one scheduled invocation. |
| IP-28 Physical call census | Reconcile observed_calls against independent process/request discovery and recorder evidence for every observed attempt. Include early bootstrap, no-report failures, retries, redirects, probes, comparisons, artifact calls, and the final control tail. Missing independent call closure gives cost_unknown. A report's own request list does not close this census. |
| IP-29 Call identity | Each `(run_id,run_attempt,job_instance_id,seq)` occurs once and joins one observed attempt. Reconcile aliases or repeated source observations without dropping physical retries. A conflicting supplied request identity gives demand_invalid. Missing identity proof gives cost_unknown. |
| IP-30 Call ownership | Every physical call has exactly one validated inventory or control owner, or stays explicitly unowned. Item retries/probes belong to their acquisition. Shared bootstrap/control is never multiplied by item/day count. Unproved ownership gives cost_unknown. Conflicting supplied owners give demand_invalid. |
| IP-31 Run-owned control | Operational control stays with its actual attempt, outside day requests. No-part/capture/manual control remains costed. Both-null control ownership grants no model service. It creates neither another invocation nor another budget allowance. |
| IP-32 Actual budgets | Derive actual budget identity from retained authority/response evidence. The own-token reader uses its repository's Actions budget. Pod artifact/metadata calls retain the pod's actual App budget and are not relabelled reader calls. Unknown attribution gives cost_unknown. |
| IP-33 Physical prices | Count each REST API attempt as one physical REST request, even if free or failed. Keep primary charge separate. Count GraphQL points once. Verify prices/lower bounds from observations and the existing source-backed Family plan. Unknown charges give cost_unknown, not a one-point default. |
| IP-34 Paid lower bounds | Recompute each attempt's budget groups from observed_calls. Check raw_requests, rest_requests, primary_units, unknown_requests and canonical order. Do not erase earlier failures after later success. Null totals or missing sources never become a zero-total claim. Contradictory supplied totals give demand_invalid. |
| IP-35 Control price | Recompute each declared control item's finite fixed_cost from its one reader_invocations family ownership, including conditional/recovery bounds. Traversal is not fixed_cost. Unproved finite count/price gives cost_unknown. A supplied total mismatch gives demand_invalid. |
| IP-36 Tail closure | Require independent attempt-close and control-tail evidence through call_fence for a complete actual-control claim. A kill, missing report, absent finalizer, or self-asserted closure is insufficient. Missing tail proof gives cost_unknown while known calls remain. |
| IP-37 Not released | Producer and pod use the actual attempt-scoped run_started_at and the trusted production not_before/capture_at. Require complete independent absence-of-relevant-call proof, including early and final control work. Null/masked/ambiguous/unjoined start gives source_coverage. Missing call proof gives cost_unknown. Neither is demand_invalid for a well-formed report. Replay checks only the already-validated assignment and permitted not_started/pending shape. |
| IP-38 Assignment credit | Producer and pod bind a production control report to this validated actual invocation, then the existing private owner, part, root, and continuation chain. Replay validates those joins. Another invocation's report cannot complete the control item. Missing source gives UNKNOWN and no service credit. |
| IP-39 Gaps and reasons | Derive every missing-evidence gap and common Reason. Union independent failures without converting unknown to success. Every unowned attempt has cost_unknown/item_id:null. Omitted or falsely cleared gaps give no pass. Preserve API42 complete ordered reasons in the conformance wrapper. |
| IP-40 Ordering | Enforce the exact canonical orders above and API42 source-identity ordering. Do not deduplicate equal release instants. Reject conflicting duplicate rows with demand_invalid. |
| IP-41 Isolation | This private proof adds no API42 report, part, population, or index member. Public bytes contain no EvidenceRef, Dispatch URI, issue key, or private source identifier. No seeded/operational progress, repository budget, acquisition, or view receives cross-credit. |
| IP-42 Evidence status | Derived synthetic payloads prove conformance behavior only. Captured status alone proves nothing. Require the independently retained bytes and producer/pod validation before actual-run/no-call/cost claims. Offline replay adds no trust authority. |

`Gap` has exactly `{code,kind,invocation_key,item_id,attempt,request,evidence}`. `code` is cost_unknown or source_coverage. `kind` is the schema's closed 15-value enumeration. Key/item fields are nullable Text. Attempt and request use the declared nullable identity types. Evidence is Source?. Use the narrowest affected item where it is known. Use null for unowned/global evidence. `attempt_start_unproved` maps to source_coverage. Unknown invocation/cardinality/ownership/call/tail/price predicates map to cost_unknown. Independent source-mapping failures may require both codes as separate gap records.

The gap kinds are `schedule_missing`, `source_event_missing`, `association_unproved`, `bound_count_unproved`, `bound_release_unproved`, `attempt_census_unclosed`, `attempt_binding_unproved`, `attempt_unowned`, `call_journal_unclosed`, `call_unowned`, `charge_unproved`, `carry_in_unproved`, `source_mapping_unproved`, `attempt_start_unproved`, and `control_tail_unproved`.

### Candidate v2 operation and compared observations

The wrapper's `components` names each reader that runs the selected predicate on the same documents and returns the complete expected object. It is not a selector for a different computation. Source-release multiset and one-to-one invocation/control fixtures run under `producer`, `pod` and `replay`. Actual-source, call-census, identity, price and tail fixtures run under `producer` and `pod`; they do not make replay acquire actual-run authority. The validator boundaries below still apply.

`field_schema` produces no observations. Its acceptance of explicit gaps means only that the closed representation can hold UNKNOWN. It does not accept the missing-evidence claim. `reason_stage` is not a compared result; case descriptions state the selected predicate.

Shared observation definitions are in `observations/shared.json`. For `invocation_multiset`, `source_population_count` counts source-derived eligible opportunities, not executions. `observed_core_requests` counts retained physical REST requests, not declared model demand. `primary_core` sums the observed calls' evidenced exact core charges or justified bounds and is null when a contributing charge has neither. `unknown_requests` counts each observed request with unproved charge class or owner once. An unclosed census or tail can leave an unknown number of additional requests without inventing a number for this counter. Both-null run-owned control has a known actual owner even though the invocation allowance is unproved. `report_written` is a boolean, not an artifact locator or null.

The closed typed definitions of the following private observations are in `observations/invocation.json`:

| Observation | Unit and exact computation |
| --- | --- |
| `invocation_declared_control_core_requests` | Physical REST requests, finite model bound. Under IP-12 and IP-35, sum the supplied control items' `fixed_cost.core` after checking each one-to-one owner and its plan. |
| `invocation_carry_in_core_requests` | Physical REST requests, finite model bound. Under IP-15 and IP-35, sum those full original control costs whose source release precedes `week.start`, including a declared carry-in whose eligibility proof is missing. Never substitute remaining baseline work. |
| `invocation_paid_core_lower_bound` | Evidenced charged core units. Under IP-33 and IP-34, sum `primary_units_lower_bound` once per observed core call, retaining known terms when any other term or completeness predicate is unknown. |
| `invocation_control_complete` | Boolean. Under IP-24 through IP-26, IP-28 through IP-30, IP-32 through IP-34 and IP-36 through IP-39, the case's finite attempt census, actual identities including attempt-scoped starts, call census, owners, charges and tails are all independently reconciled. This is not an item's public `request_journal_complete` or captured qualification. |

The standard control contract and query plan prove one base request and at most seven additional recovery requests for each declared invocation: `1 + 7 = 8`. Four opportunities therefore declare `4 * 8 = 32` physical REST requests as a model bound, even if only one opportunity has an observed attempt. In `capture-control-cost`, that attempt belongs to item-3 and has exactly two observed requests, each charged one core unit. Thus the compared answers are declared bound 32, observed requests 2 and primary core 2. The two requests fit item-3's bound of eight. The other three opportunities remain declared demand; they are not fabricated observed requests. API42's Control ownership and IP-16, IP-33 through IP-35 require this separation.

The two carry-in cases have five declared control items, so the total model bound is 40 and the carry-in's full original bound is eight. Their empty observed-call array does not mean eight observed requests. The missing carry-in proof leaves its eligibility UNKNOWN without changing that original declared bound.

### Concrete missing-evidence controls

`observed-control-closed` supplies the positive half for all seven controls below. Its raw synthetic source separates attempt-discovery pages, attempt metadata, process/call closure, request observations and the final control tail. It defines one manual capture attempt and two one-unit REST calls. Each negative changes one evidence predicate and updates its dependent gap, unknown counter and digests; every unrelated source, release, owner and population join stays valid.

| Case suffix under `c42-invocation-format-` | Changed predicate and exact expected result |
| --- | --- |
| `attempt-census-unclosed` | IP-25: discovery page 1 names page 2, but page 2 is unavailable. `incomplete`, `cost_unknown` for the whole scope. The two known paid units remain; an unknown number of undiscovered requests is not zero. |
| `attempt-binding-unproved` | IP-24 and IP-26: the retained metadata cannot identify the actual run. `incomplete`, `cost_unknown` and `source_coverage` for item-3. Both model call-owner joins remain unproved (`unknown_requests:2`), while their actual budget and two paid units remain known. |
| `call-journal-unclosed` | IP-28: the known process has no terminal recorder record. `incomplete`, `cost_unknown` for item-3. Two observed requests and two paid units remain known; no total-call claim follows. |
| `call-unowned` | IP-30: one retained request has no proved purpose/owner. `incomplete`, `cost_unknown` for item-3, one unknown request, and two paid units retained. The validated attempt gives the narrow affected item even though this call's inventory/control owner is unknown. |
| `charge-unproved` | IP-33 and IP-34: one retained request has no price or positive evidenced lower bound. `incomplete`, `cost_unknown` for item-3, `primary_core:null`, one unknown request and the other request's one paid unit retained. The model-only eight-request recipe is not evidence of this actual request's charge. |
| `attempt-start-unproved` | IP-26, IP-37 and IP-39: the actual attempt-scoped `run_started_at` is null in both metadata and proof. A retained `created_at` cannot replace it. `incomplete` with `source_coverage` for item-3; the two observed, priced calls remain. This operation claims no `not_released` report result; that separate operation makes an affected report item unserved. |
| `control-tail-unproved` | IP-36: independent final-tail bytes and their proof binding are absent. `incomplete`, `cost_unknown` for item-3, with both known paid units retained. Attempt completion and earlier process closure do not prove the final control tail. |

Every negative has `invocation_control_complete:false` and `r5_credit:false`. None supplies contradictory bindings, so none is `demand_invalid`. A supplied contradiction is still checked independently and is not hidden by an unknown qualification. `runtime-fixture-not-captured-proof` retains the actual-source missing-prerequisite control under producer/pod scope: its explicit missing run-identity bytes, rather than a component label or synthetic provenance alone, cause `source_coverage` and `cost_unknown` on item-1 and preserve two paid units.


### Boundary of each validator

The private producer applies IP-01 through IP-42 to the retained source inputs within its claim. The pod applies the same predicates relevant to accepted production evidence. In particular, IP-02, IP-25 through IP-38 require producer/pod source validation. The pod obtains run-start and call bytes from own-token artifacts. Its bounded run/attempt/artifact reads validate provenance only. They do not discover the workflow population or read job logs.

Replay applies IP-01, IP-03, IP-04, IP-06 through IP-24, IP-35, IP-38 through IP-42 within its existing offline boundary. It checks retained local bytes and digests that its input bundle provides. It repeats source/event derivation and source-release multiset matching from its frozen inputs. For IP-02 and IP-25 through IP-37, it consumes the existing producer/pod-validated assignment and source bindings. It does not turn asserted flags, reason arrays, or a schema pass into actual-run or no-call evidence. If that validated binding is absent, the affected credit stays UNKNOWN.

No validator uses invocation_key, part_digest, a later continuation, an artifact name, a signature, or a digest alone as source proof. No validator creates a new authority file, public validated flag, collector, service allowance, or execution boundary.

## Conformance inputs versus captured evidence

The separate new-branch wrapper labels synthetic inputs DERIVED and pins their exact schema revision. This appendix defines no replacement wrapper or test runner. It does not modify the unchanged legacy v5 wrapper or its cases.

Synthetic cases may contain deterministic invented IDs, commits, timestamps, and retained raw fixture bytes. They must use `evidence_kind:"derived_synthetic"`. Such bytes test parsing, joining, ordering, reconciliation, and reasons only. They make no capture, real source completeness, numerical price, or production-run claim.

A future captured payload uses `evidence_kind:"captured"` only with separately retained real source files and real artifact metadata. Missing facts remain explicit nulls and gaps. There is no fake complete or validated field. No runtime test, capture, upload, or numerical proof was performed by writing these definitions.
