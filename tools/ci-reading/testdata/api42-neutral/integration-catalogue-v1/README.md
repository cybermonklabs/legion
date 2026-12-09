# API42 producer integration formats, revision 1

## Status and governing sources

This bundle defines private evidence payloads and concrete derived conformance inputs.
It supplies no captured evidence or runtime implementation.
Schema acceptance proves structure only.
A synthetic fixture can test a selected parser, join, arithmetic or transition after its executor runs.
It proves no actual execution, source completeness, no-call claim, measured price, service or budget pass.
Publication of this bundle claims no executor result.

The governing combination is specification v48, Verification v47 and API-record contract v42.
The archive retains their text under the sibling `v48/` and `v47/reviewed/` paths.
`governing-sources.json` lists each immutable document reference, canonical content digest, retained member and retained-byte digest separately.
A canonical content digest is not a retained-file byte digest.
The source review confirmed equal non-blank lines; the retained copies differ only in blank lines or trailing line feeds.
The original legacy v5 examples remain byte-unchanged and use their original validator, not this wrapper.

## Fixed definitions

Schema identifiers start with `https://schemas.example.invalid/legion/api42/integration/v1/` and end with the filename below.
Every schema declares revision 1.
The host identifies schemas; it is not a network service.
Resolve references from this fixed bundle only.

| File | Payload and semantic definition |
| --- | --- |
| `common.schema.json` | EvidenceRef, IDs, digests, acquisition, artifact members, mode and public reasons |
| `wire-forms.schema.json` | API42 inventory/control forms used by the cases |
| `invocation-proof.schema.json` | Private source-to-invocation, finite-slot and attempt reconciliation; `invocation-proof-format.md` |
| `opening-proof.schema.json` | Private opening, carry-in, layout, completeness and scaling witnesses; `opening-proof-format.md` |
| `census-proof.schema.json` | Fixed-fence census parts; `journal-proof-format.md` |
| `verification-part.schema.json` | Same-mode targets, progress and failures; `journal-proof-format.md` |
| `combined-day-input.schema.json` | Private derived Combined day premises: receipts, lanes, stream boundary, inventory index and raw traversal; `journal-proof-format.md` |
| `sole-health-proof.schema.json` | Actual-source inputs and model-only copy classification; `sole-health-proof-format.md` |
| `check-proof.schema.json` | Integrated recording and ceiling evidence; `check-proof-format.md` |
| `operation-input.schema.json` | Closed derived computation adapters, not public protocol members |
| `operational-input.schema.json` | Closed operational/selector/not-released adapters; `operational-format.md` |
| `conformance-case.schema.json` | Concrete case wrapper with typed observations |
| `conformance-catalogue.schema.json` | Catalogue and member-digest manifest |
| `fixture-resolution.schema.json` | Local resolver for isolated derived conformance only |

`index-route-format.md` defines the selected index/parts/view checks.
It does not add a public artifact member or a public cost schema.
Every new typed object is closed, except an identified arbitrary JSON matrix/value.
Keep explicit nulls, array order and decimal-string IDs and EvidenceRef versions.
A schema pass never turns a missing source or declared gap into proof.
`NewDemand` and `NewDemandItem` project inventory/control branches only.
Production demand also validates the unchanged legacy branches and the complete requesting-block inventory.

## Concrete case and comparison

`catalogue.json` lists case IDs, member digests, components, operations and complete expected objects.
Each case supplies concrete files through closed document descriptors.
Verify every descriptor digest before parsing; reject duplicate JSON keys and non-finite numbers.
Document IDs are unique within a case.
Select inputs by their roles, IDs and schema targets, not descriptions, expected answers or incidental diagnostic text.
Execute the declared operation within its documented input scope.
A source/provenance prerequisite for that scope cannot be bypassed by choosing a narrower computation.

Execution and comparison are separate phases.
First execute the operation and its input-selected variant, in its specified validation order.
Compute its outcome, complete ordered public reasons, item-state projection and all applicable registered observations whose prerequisites were established.
An earlier refusal stops dependent checks as API42 requires; it does not invent their outputs or reasons.
Do not read expected values to choose a variant, a validation path, a source qualification or a calculation.

The names listed in `expected.observations` declare the comparison projection, not the execution scope.
After execution, select those names from the computed observations and compare every selected value exactly.
A requested name that the input variant cannot compute is an invalid conformance case, not a default value.
The projection can omit additional quantitative assertions, but cannot suppress any required check, outcome, reason, item state or qualification.
The operation's `mandatory_observations` in `observations/components.json` must be listed in every non-reject case.
Private receipt cases also compare their complete typed expected_receipt, regardless of wrapper observation selection.
A refused input grants no credit, even when its short-circuit result has no qualification observation.

Compare the resulting full expected object: outcome, all public reasons, the complete item-state projection and the declared observation projection.
Compare reasons exactly, not by containment.
Sort reasons by code bytes, then null item first, then item bytes; remove exact duplicates.
Sort observations by name bytes; names are unique.
Private health/check reasons stay in their typed receipts, outside API42's public reason enum.

### Item-state projections

An empty `item_states` means this selected computation returns no validated item-report state.
It does not mean the input contains no items, that no requests occurred, or that an unknown state became zero.
No `reject` outcome returns a validated item state.
For other outcomes, use this fixed operation/input-variant projection:

| Operation or variant | Exact `item_states` projection |
| --- | --- |
| `field_schema`, `demand_shape`, `canonical_connections`, `family_arithmetic` | Empty: structure, key or arithmetic checks compute no report state |
| `population_binding` (reader, service, opening and index variants) | Empty: binding/source predicates compute no report state; affected item IDs remain in reasons where required |
| `invocation_multiset`, `private_selector_assignment`, `operational_derivation` | Empty: these compute invocation/assignment/admission/selection facts, not item report-state transitions |
| `weekly_completion` | Empty: the queue computes required/completed/unread resource work; these are not API42 report-entry states |
| `sole_health_receipt`, `check_proof_receipt` | Empty: the full private receipt carries its own result, not public item report states |
| `report_history` with a valid history | One row per assigned part item, in part order, taking its state from the newest report in the validated single chain |
| `report_history` with no report or an invalid part/history | Empty: no validated current report state; items still count as unserved with exactly the reasons API42 specifies |
| `journal_progress` with a non-reject result | Exactly the acquisition item's validated state after the checked history, using the journal appendix's closure and terminal rules |
| `not_released_evidence` with an admitted assignment/entry | Exactly that entry's `not_started` state; missing start/no-call proof leaves it unserved rather than deleting the admitted state |
| `not_released_evidence` with a refused binding or entry shape | Empty: there is no admitted entry state |

These projections are independent of which observations a case compares.
They need not match across operations examining different aspects of the same retained fault.

All wrappers have `provenance:"derived"`.
Proof inputs use `evidence_kind:"derived_synthetic"` where that field exists.
An accepted structural representation of a failed or unknown claim does not accept the claim.
A derived actual-source health input cannot qualify for captured exclusion.
Model-copy fixtures carry conditional expected results, not actual source certificates.

### Components and trust boundaries

`components` is a non-empty ordered list: producer, pod, replay, runtime.
Each listed component executes the same selected computation and compares the same full expected object.
A component label cannot change an answer on otherwise identical computation inputs.
`observations/components.json` records allowed components and common computations that require all listed readers.
Predicate-specific subsets name only readers assigned that predicate by API42 and the defining appendix.
Shared closure fixtures run through each applicable reader; they do not give readers new authority.

| Component | Responsibility |
| --- | --- |
| `producer` | Validate retained source facts and private authorizations within the selected claim |
| `pod` | Validate own-token artifact evidence and its bounded provenance joins; no population acquisition or job-log read |
| `replay` | Offline checks assigned by API42, over frozen inputs and existing validated source/assignment bindings |
| `runtime` | Reader encoding, selection and local transition logic; actual runtime claims still require the real workflow |

Producer/pod actual-run, no-call and requesting-source checks differ from replay's consumption of validated bindings.
Use distinct cases where those computations differ.
Replay does not read source text for selector authority, repeat live provenance reads or execute operational selection.
Runtime does not read a private dispatch record.
A derived runtime fixture grants no actual runtime or service credit.

## Operations

| Operation | Selected computation and source |
| --- | --- |
| `field_schema` | Validate the supplied documents against their exact schema URIs, including a named `$defs` target. Accept or reject structure only; no observations or semantic item states |
| `demand_shape` | Validate the supplied demand/query-plan branch, digests, roster and legal Family/CountRule combinations. Query-plan-only inputs test that projection, not absent source or pricing proof |
| `population_binding` | Recompute the supplied population/source/repository, reader or two-view binding. Opening and index variants follow `opening-proof-format.md` and `index-route-format.md`. A reference proves equality only, not request coverage |
| `invocation_multiset` | Derive releases from frozen sources/calendar, then reconcile associations, ownership, finite slots and actual-attempt bindings under `invocation-proof-format.md`. Keep paid unowned calls and UNKNOWN values |
| `private_selector_assignment` | Check authorization and exact assignment under API42 Private authority and `operational-format.md`. Producer checks the requesting source; replay uses the immutable dispatcher record, never its natural-language source |
| `report_history` | API42 check order, then per-part assignment, identity/root/chain, append-only requests, page state and paid-refetch invariants. A malformed history invalidates every item assigned to that part |
| `not_released_evidence` | Apply API42 Independent not_released validation and `operational-format.md`. Producer/pod prove actual attempt start and no calls; replay checks shape and the already-validated assignment |
| `canonical_connections` | Canonicalize source/target-domain roots, family isolation, ordering, connections_digest and supplied result scope under API42 Canonical connection wire keys. Six root encodings; recovery uses base-family units and adds no root |
| `family_arithmetic` | Compute request/page-wave and declared-price arithmetic from complete raw connection counts. Unknown/disagreeing prices remain unknown, not zero; this computes no measured production price |
| `weekly_completion` | API42's 168-hour release/FIFO/resource-grid computation over explicit caps, measured-service premise, pace, primary limits, per-item charges and hourly other-use. Keep the deadline, unread reasons and known-failure precedence |
| `operational_derivation` | Apply `operational-format.md`: runtime mode/day/attempt selection, or the producer/replay report derivation check replacing API42 checks (1) to (3). These are separate input variants, not a second replay executor |
| `journal_progress` | Replay same-mode verification and census history under `journal-proof-format.md`: fixed fence, all targets, per-cause progress/failures, non-counting events, refetch invalidation and full terminal predicate |
| `sole_health_receipt` | Recompute the source/model classification and entire private receipt from proof_input, expected_context and source bytes under `sole-health-proof-format.md`. Ignore only checker_revision and checked_at in receipt comparison |
| `check_proof_receipt` | Recompute selected source/numeric predicates and the declared mutation under `check-proof-format.md`. Compare receipt outcome and every ordered component/subject/outcome row |

Each private receipt case has exactly one proof_input, expected_context and expected_receipt.
The expected receipt is an answer, never an input to validate and echo.
`source_classification` precedes captured-credit qualification.
`component_outcomes` reports computed comparisons, not supplied execution flags.
Synthetic source premises and process metadata never become captured or executed proof.

### Outcome scope

Outcomes describe the selected operation; they do not replace API42's end-to-end verdict.
`accept` means the selected acceptance predicate holds, except for operations whose result denotes item service rather than acceptance.
`not_released_evidence` always returns `unserved` for its admitted not-started entry, including valid evidence: the item has not been served.
Its source/shape authorization result is compared separately; see `operational-format.md`, "Independent not_released evidence".
`unserved` also covers no-report assignments and other local item-service failures under their stated rules.
The full API42 completion result retains its specified incomplete/demand_invalid behavior for invalid histories.
`incomplete` retains missing required evidence, null values and known lower bounds.
`fail` reports a proved failure even beside an unknown input when the selected rule requires it.
For example, a known unreadable job or demand impossible even at maximum headroom still fails the weekly check.
There is no blanket precedence that lets UNKNOWN hide such a failure.

For `journal_progress`, `terminal_unknown` requires the complete terminal journal predicate: every target verified or twice failed, and every census cause closed or terminal-unresolved.
One twice-failed target or cause alone is not a terminal acquisition.
The two private receipt operations define their own outcome projections, which carry no journal meaning.
`check_proof_receipt` projects a private receipt outcome of `unknown` to `terminal_unknown`, `fail` to `fail` and `pass` to `accept` (`check-proof-format.md`, step 8 of the operation).
`sole_health_receipt` uses `incomplete` for an unqualified synthetic receipt and `reject` for its three integrity controls (`sole-health-proof-format.md`, "Predicate, qualification, and whole-result comparison").
`journal_progress` reports journal, census and cost reasons in every component.
A separately proved `r7_complete:true` never suppresses a journal source_coverage reason.
It grants neither priced nor served R5 credit.

### Typed observations and units

`observations/shared.json` and the slice registries define every allowed observation with its value schema, operations, unit and exact computation.
The wrapper's closed name/typed-value alternatives match these registries.
The computation comes from the selected input documents and cited contract/appendix rule, never from the expected value.
Slice prefixes distinguish opening, journal, invocation, operational, index and core/history quantities.
Those registries and their semantic appendices define every slice-specific projection and its ordering.

| Shared quantity | Meaning |
| --- | --- |
| `demand_core_requests` | Physical REST requests required by the selected demand, before primary charge |
| `observed_core_requests` | Physical REST requests accounted for by retained call evidence, including retries and failures |
| `primary_core` | Declared required primary core units or evidenced primary core units, as the operation's explicit formula defines; unknown contributions yield null, not zero |
| `graphql_requests` | Physical GraphQL requests, distinct from points |
| `graphql_points` | Declared/evidenced GraphQL points; unknown or conflicting price yields null |
| `unknown_requests` | Physical requests whose charge or owner remains unknown |
| `connections_digest`, `result_digest` | API42 canonical digests or explicit null before their required closure |
| `selected_target` | Oldest outstanding `{run_id,run_attempt}` in numeric fence order, or null |
| `journal_complete` | The item's request_journal_complete after the checked history |
| `r7_complete` | Combined data-day completeness, independently of cost/journal closure |
| `r5_credit` | Priced/served credit; derived provenance never grants it |
| `cursor_advance` | Whether the operational cursor advances past the checked day |
| `served_mode` | Selected served mode: seeded, operational or none |
| `marker_written`, `report_written` | Whether the checked execution writes that artifact, not whether an arbitrary artifact name exists |
| `bound_slots_used` | Finite invocation-bound slots consumed by matched invocations |
| `source_population_count` | Members of the source population projection computed by the operation |
| `source_classification`, `component_outcomes` | Computed private receipt projections defined above |

An observation named required_core cannot mix demand, evidence and charge: that ambiguous name is absent.
Incidental reason-stage labels belong in description, not expected output.
`field_schema` produces no semantic observation; paired semantic cases hold those assertions.
WeeklyQueue requires explicit primary limits and per-item REST charge premises.
A free REST request still consumes physical service/cap units.
The adapter supplies no default primary limit or price.

The independent oracle and production adapters are implementation work in the replacement plan.
They must execute the concrete cases before recording their passes.
This format adds no collector, endpoint, grant, allowance, public top-level member or replay authority.

## Evidence references in derived fixtures

`fixture-resolution.json` maps neutral synthetic artifact references to exact retained fixture bytes.
Its version strings and byte digests are concrete test data.
These references do not identify real Dispatch artifacts.
Enable this mapping only in the isolated conformance executor.
Production readers must reject fixture-only resolution and require the real immutable publication and actual source/run/artifact provenance.

Verify file bytes before selectors.
Keep raw source bytes unchanged.
JSON pointers, line selectors, archive members and relative paths follow their defining appendices.
Reject traversal, ambiguous archive members, conflicting identities and digest cycles.
A proof cannot refer to itself or an archive containing itself.

## Publication and implementation order

The architect reviews this exact candidate bundle and publishes the fixed `api42-integration-catalogue` artifact on ACME-1012.
Its publication record supplies the real artifact identifier, version and outer byte digest.
Consumers pin that version and `catalogue.json` member digests.
A changed definition requires a new reviewed version.
No future captured artifact identifier or version is invented here.

The following are fixed private publication routes on ACME-1012, not existing captured artifacts.
The architect supplies their real artifact IDs, versions and exact-byte digests after publication.
Consumers use only those immutable references.

| Payload | Proof route | Earlier source route and later independent result |
| --- | --- | --- |
| Invocation association | `api42-invocation-proof-json` | `api42-invocation-proof-sources-tar-gz`. Bind through existing schedule/row EvidenceRefs |
| Opening and completeness | `api42-opening-proof-json` | `api42-opening-proof-sources-tar-gz`. Bind through existing coverage/frontier EvidenceRefs |
| Sole-health eligibility | `api42-sole-health-proof-json` | Publish `api42-sole-health-proof-sources-tar-gz` first, then proof, then `api42-sole-health-check-result-json` |
| Model-only classification | `api42-health-model-inputs-tar-gz` | Original actual-source proof first. Publish `api42-health-model-results-tar-gz` after checking the frozen trace/source-copy relation |
| Integrated recording | `api42-c-records-proof-json` | `api42-c-records-proof-sources-tar-gz`, as `check-proof-format.md` specifies |
| Integrated ceiling | `api42-c-ceiling-proof-json` | `api42-c-ceiling-proof-sources-tar-gz`, as `check-proof-format.md` specifies |
| Census and verification progress | Existing digest-listed index parts only | Operational `ci-inventory-day-<YYYY-MM-DD>` or seeded `inventory/<item_id>/index.json` inside `reading-run-report`. No standalone progress artifact |

These private routes add no API42 field or public source reference.
Raw sources precede normalized proofs.
An independent result references the earlier proof publication, never an enclosing archive containing itself.

S2 supplies early recorder and legacy-reading measurement code.
S2b follows S2 on Legion main as a separate main-based pull request.
It supplies the shared operational reader, cursor, journal, census and Legion default-branch caller.
It does not wait for S4, the consumer merge or numerical proof, the other five callers' production observations, or issue closure.
A real default-branch schedule/attempt-1 report/day-index pair follows that merge.
That pair precedes the consumer's operational positive and numerical proof.
It does not replace the separate two-consecutive-day production check.
The other five callers and their independent final proofs remain required.

Actual invocation/opening evidence and index parts follow the runnable implementation through existing API42 reference and artifact routes.
Actual sole-health, integrated recording and ceiling evidence follows its own checks and source validation.
Publish the latter before producer `t-replay` and the corresponding consumer proof.
Neither publication waits for the producer's complete replay or issue closure.
Preserve same-head binding and independently justified revalidation.
The fixed result slugs for recording and ceiling appear in `check-proof-format.md`.

The sole-health assessment remains separate from API42 raw counts, charges, peaks, missing contributions and contract verdicts.
Exclude only an independently eligible health contribution from that separate assessment.
The assessment applies to a budget owner only while an anonymous product contribution of ours remains on it.
Then it includes every contribution on that owner except an eligible health caller: each product contribution, health when it is not eligible, every other in-scope unknown, and the retained shared-IP background.
With no such product contribution, external shared-IP background alone does not decide it.
An in-scope unknown still prevents a separate assessment pass.
`sole-health-proof-format.md`, "Scope1 known answers", gives the owner derivation.

The root's scope clarification is `dispatch://ACME-1004/comment/f119c5c6-fbb2-5c60-a48b-1ef7596b5bf8`.
A source-proved health-only machine has no anonymous product caller in that separate assessment.
Its raw unbounded background and API42 verdict remain unchanged.
The model-only reuse rule is `dispatch://ACME-1012/comment/3e4da138-55d8-596c-afba-ae53793796ed`.
It requires the independently checked selected trace, frozen copy relation and six unchanged context predicates.
It never rewrites an actual certificate or grants a new actual machine eligibility.
Reports identify inherited conclusions as model-derived, not measured.
