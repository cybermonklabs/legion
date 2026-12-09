# Operational and private-boundary conformance appendix

## Status and scope

This appendix adds derived synthetic inputs and hand-derived expected answers to candidate v2. It adds no product code, captured artifact, operational replay executor, public field, private selector authority or validation flag. The structure validator runs no semantic operation.

The governing clauses are [API42](../v47/reviewed/con-v42.md), **Operational scheduled execution**, **Private authority and component checks**, **Independent not_released validation** and **Order of the checks**. The parent specification is [v48](../v48/spec48-body.md); the protocol acceptance check is [Verification v47, c-inventory-protocol](../v48/verif47-body.md). This slice answers B3 of [the cumulative core-format review](../v48/core-format-review-1a9de952.md).

`operational-input.schema.json` is draft 2020-12 and uses closed objects. Its `$id` is `https://schemas.example.invalid/legion/api42/integration/v1/operational-input.schema.json`. It reuses the existing `operation-input.schema.json#/$defs/ReportContext` unchanged. Public `Part`, `RunReport`, `ModeMarker`, report-entry, acquisition and locator forms remain the existing wire/common definitions.

## Components and authority

| Predicate | Components | Boundary |
| --- | --- | --- |
| `runtime_selection` | `runtime` | Computes scheduled admission, bounded lookup, selection and required marker/report behavior from synthetic run inputs. It reads no private dispatcher record. |
| `derivation_check` | `producer`, `replay` | Checks a supplied operational report. It does not execute operational selection. |
| `artifact_admission` | `pod` | Checks the report/day artifact provenance and acquisition join. It acquires no population or job log. |
| `requesting_source_authorization` | `producer` | Compares the production selector required by the requesting source with the candidate dispatcher record. |
| `selector_binding` | `producer`, `pod`, `replay` | Uses the immutable dispatcher record to validate the assigned public selector and report scope. Replay does not interpret source text. |
| `not_released_source_evidence` | `producer`, `pod` | Checks actual-attempt start and complete independent no-call evidence from the own-token reading artifacts. |
| `not_released_shape_assignment` | `producer`, `pod`, `replay` | Checks only the supplied immutable assignment and not-started report shape. Replay neither acquires nor re-proves source evidence. |

These sets follow the parent's component correction to the initial brief. No runtime reader of private records is introduced. Shared fixtures compare the same complete expected object only across readers of the selected predicate. In particular, the replay's shape-only predicate has no attempt-start, no-call or source-authorization observation.

The existing dispatcher record is the only private selector authority. `dispatch_record_ref` resolves that exact record. `requesting_source` is an in-memory derived projection of the source requirement used by the producer's check, not a new authority publication. Text and an unassigned second record are decoys in the replay binding cases. They cannot replace the designated record. No `validated` or caller-controlled reason-suppression flag exists.

## Inputs and local resolution

Every case has a canonical wrapper and an `operation_input` document. The input references a named closed definition. The wrapper also includes the selected report, public projection, designated dispatcher record, report context and external source witness as separate documents where that predicate uses them. Repeated embedded objects and separate documents have identical canonical bytes.

| Definition | Input shape and purpose |
| --- | --- |
| `PinnedContext` | Repository name and immutable decimal ID, one workflow path, default branch, source revision and pinned query-profile digest. |
| `ArtifactMetadata` | Artifact name, repository, run/attempt, workflow, branch, revision, event, expiry and exact payload member/digest. The name alone is insufficient. |
| `RuntimeSelection` | Pinned/current `ReportContext`, run start, newest-first marker candidates, cursor candidates, optional seeded report with production availability/resource facts, work-test errors and a stop stage. |
| `MarkerCandidate` | Independent run context plus nullable marker artifact and exact existing `ModeMarker`. A run with no marker still occupies one lookup-depth position. |
| `CursorCandidate` | Run context, exact report artifact/report and finite incomplete-unit facts. `incomplete_units` identifies page/discovery/verification units, addressing families and distinct failed run pairs; it is not a supplied terminal flag. |
| `ReportAdmission` | Pinned context, current report context, artifact/report and optional day-artifact metadata plus extracted canonical acquisition reference. |
| `Projection`, `DispatchRecord`, `Assignment` | One-item closed projections of existing public/private forms. `Assignment` retains the projection, exact dispatcher record, owning request and report. The projection digest is computed over the complete supplied projection; the record's part digest is computed over its complete part. |
| `SelectorBinding` | The immutable `Assignment` and the EvidenceRef of its designated dispatcher record. |
| `SelectorSource` | The same assignment/reference plus the producer's structured source requirement, including the source's required production item and owning request. |
| `CallWitness` | Independently supplied run/scope, actual and required intervals, before/part/after phases, expected count, retained calls, close digest, unacknowledged IDs and missing intervals. It is a private derived source projection, not a public recorder route. |
| `NotReleasedEvidence` | Assignment, unchanged `ReportContext`, attempted source field, nullable independent call witness/reference and separately retained paid calls. |
| `NotReleasedAssignment` | Assignment and immutable dispatcher-record reference only. This is the shared offline shape predicate. |

All time and ID values remain typed. IDs above 2^53 are decimal strings. Unknown values are explicit nulls. The adapter permits a raw masked `run_started_at` string through the existing `ReportContext`; the source predicate must not mistake that string for a valid timestamp.

`source_files` lists every new schema, observation registry, appendix, input, wrapper and source file, with exact byte digests. A manifest cannot list its own digest. `virtual_evidence` resolves only `dispatch://ACME-9/artifact/fixture-operational-*` at version `"1"`. Each EvidenceRef hashes the ordered canonical `files` array, and each descriptor hashes the exact member bytes. Fixture resolution is local and synthetic, never production authority.

Marker payloads and cursor reports have separate digest-bound members. Retained page locators name the supplied digest-valid member under their case tree. The pod's `day-acquisition-projection.json` is a private extracted acquisition input for the provenance/join predicate, not a replacement public per-day index. Full index/parts conformance belongs to the index slice.

Independent call witnesses and retained paid-call projections are external private producer/pod inputs. They are not serialized into the public report or inventory artifact. No `trace/` route or public per-request recorder member is added. Real recorder lines remain in their original job logs, as API42 requires.

## Predicate computations

### Scheduled runtime selection

1. Reject operational admission from another event, workflow, repository or default branch. Every scheduled attempt above 1 exits cleanly before selection: no marker, either report or work, and no failed attempt. For operational attempt 1, a current run ID not numerically greater than the newest valid operational report also exits cleanly before marker upload.
2. Inspect runs of the pinned workflow/default branch newest first, excluding the current run, and stop after at most 20 runs. Count runs without markers toward this bound. Verify each marker's run/workflow/branch/attempt and exact bytes; ignore a forged marker. The first valid marker supplies last-served mode. The lookup never reads a report. A marker uploaded before a crash still counts even if no report exists.
3. Validate cursor candidates under the operational trust boundary and choose the greatest numeric run ID, not the lexicographically greatest ID or the first supplied artifact name. Expired, wrong-workflow or otherwise inadmissible candidates are unavailable.
4. Compute due days by `read_day.end + 24 hours <= run_start`. On 2026-02-06 at 12:00 UTC, the newest due day is February 4. Apply the first API42 day rule: **(a)** no usable cursor starts the newest due day, without backfill; **(b)** a nonterminal cursor continues its day under the same profile, or starts that same day as a fresh root after a profile change; **(c)** a terminal cursor considers only the next calendar day, starting it when due and otherwise doing no operational work.
5. A seeded item supplies work only if released under its production fence, unfinished and not paused at run start. Its earlier `budget_paused` reason does not establish a current pause. The item is paused only if every resource it still needs is at or above 80% of its primary limit. The fixtures use core limit 15000, so 12000 is paused. An all-unreleased part supplies no work. A work-test error counts as no work for that mode for this run, not as a reason to starve the other mode.
6. With a valid marker, serve the other mode if it has work, otherwise the only busy mode. With no valid marker, prefer the due operational cursor, otherwise a qualifying seeded part. If neither has work, exit without moving rotation.
7. Upload the selected mode's own-run/attempt marker before any day/part work. A stop immediately after the marker has `marker_written:true`, `report_written:false` and zero work units, but its mode counts as served for rotation. At the `after_report` stage a selected run has one work unit and writes its mode-specific report. These are required synthetic transition results, not observations of an actual workflow.

The selected operational identity is sha256 over RFC 8785 JSON of exactly `{schema_version:1,kind:"operational_inventory_day",repository_id,read_day,capture_at,query_profile_digest}`. The part has compiled caps `{core:1000,graphql:1000}`, exactly `item-1`, `skip_archives`, null selection/page_sizes/read_window, and the derived inventory scope. `capture_at` is exactly the selected day's end plus 24 hours.

A same-profile continuation can retain the prior digest-valid complete page. A profile-change case supplies one such old page, so expected zero reuse is not an empty-input assertion. It selects the same day under the new identity with `continues:null` and zero old credit. An operational identity grants no seeded/R5 credit, even for the same calendar day.

Selection does not predict the selected day's later terminal result. Therefore `cursor_advance` and failed-attempt counts are compared only for no-work exits or marker-only crashes, where their zero/false value follows from the selected predicate. Terminal cursor input and selected next-day scope are separate quantities.

### Supplied operational report admission

The derivation check replaces model checks (1)-(3); it requires no demand file, projection or private dispatch record. Recompute the exact Identity object, execution digest and part digest. Enforce compiled caps, one exact item, capture fence, pinned profile and the run's repository/workflow/default-branch/schedule/attempt-1/source-revision provenance. Verify the supplied artifact member digest and its metadata. A day-artifact input additionally requires the date-specific name, the same run, and exactly the same execution/item/root/result acquisition as its report.

A valid partial report can pass this admission predicate. Admission proves neither completion nor R5 service. A failed derivation or provenance join is refused before an item result: `outcome:reject`, empty public reasons, `operational_report_admitted:false`, and no admitted scope/digest. No new API42 diagnostic reason is invented. These cases do not run checks (4)+; the supplied report has a single root and no assignment conflict. History checks remain mandatory in the full consumer and are tested by their own operations.

The caps-mismatch case changes only caps and recomputes the part/member digests. The profile case changes only the consumer's pin; all report digests still recompute. Wrong-workflow, branch, repository, event, attempt, revision, expiry, report-name and day-acquisition cases change their named admission predicate while retaining byte-valid documents.

### Private source authorization and assignment

The producer's source check compares the candidate record's item/production selector and owner to the requesting source requirement. A substituted quiet day or earlier control availability is refused before dispatch, with `outcome:reject` and no public item reason. A true match accepts that source predicate only.

The shared assignment check recomputes the projection's execution digest and the designated record's part digest; requires record/report/part identity and exact assigned selectors; checks item ID, owner mapping, repository ID, profile, shared null/read-mode fields, a single UTC production day and `capture_at >= read_day.end+24h`, or the assigned control invocation/availability. A complete inventory report's result digest is recomputed from that assigned production scope, connections digest and ordered page identities. The valid inventory case deliberately maps production February 4 to replay pricing January 30. API42 imposes no calendar equality between those two domains.

A report using requesting text or another record cannot replace the immutable designated assignment. Such binding failures leave item-1 unserved with exactly `demand_invalid`; unrelated digests are recomputed. The designated assigned selector remains an observable value even when the report is refused. A shape-valid assignment proves no source equality, price, service or complete day.

### Independent not_released evidence

First require the supplied immutable assignment and the new-branch `not_started` entry with `unread_reason:not_released`, a single null-bounds pending slice, zero unreadable jobs and no inventory item requests/pages. For controls the absent `requests` member is only the existing shape; it proves no zero-call fact.

For producer/pod source checking, join `attempt_metadata.run_id/run_attempt` to the report's actual pair. Use its independently acquired attempt-scoped `run_started_at`, never original `created_at`. Normalize a null, masked or unjoined value to UNKNOWN. The fixtures that select `created_at` have no authoritative attempt start and therefore cannot authorize the claim. Compare the proven start strictly before production `capture_at` or `not_before`, never against replay release time.

The independent call witness must join the report pair and scope, cover the whole required interval, and include before-part-discovery, part-work and after-report-serialization phases. Require exact expected/observed count equality, a recomputed canonical call-array close digest, no missing interval and no unacknowledged ID. Inventory scope requires zero inventory item calls; separately owned run-control calls remain paid. Control scope requires zero calls across every control phase, including bootstrap/discovery and post-report work. A missing phase or witness cannot be repaired by an empty report request list.

A valid not-started item is still unserved and gets no R5 credit; the valid evidence case has no public reason. Missing identity/time evidence adds exactly `source_coverage`. Incomplete independent call evidence adds exactly `cost_unknown`. Both reasons appear only when both premises are missing. Known paid lower bounds are the sum of charged core units over distinct retained request IDs; the inventory missing-evidence cases keep three known run-control units, and the missing-control-evidence case keeps three selected-control units. These otherwise valid reports never acquire `demand_invalid` from missing evidence.

The replay/shared shape predicate reads only the immutable record, projection and report. It compares the shape/assignment result without any source-evidence authorization observation. A malformed not_released state or contradictory assigned capture fence is an invalid history/binding and leaves item-1 unserved with exactly `demand_invalid`. No blanket outcome precedence is added: each expected outcome follows the selected predicate above.

## Compared observations

`observations/operational.json` is the typed registry. Every row gives a value schema, unit, allowed operations, exact computation and governing clause. All object-valued observations are closed; nullability is explicit. Observation rows in each expected object are unique and sorted by name bytes.

| Observation | Unit |
| --- | --- |
| `operational_selected_day` | UTC calendar day or null |
| `operational_execution_digest` | digest or null |
| `operational_continues` | run identity or null |
| `operational_cursor_rule` | day-selection rule: a, b, c or none |
| `operational_marker_candidates_inspected` | workflow runs |
| `operational_last_served_mode` | mode |
| `operational_reused_pages` | retained complete pages |
| `operational_work_units` | day or part work units |
| `operational_failure_count` | failed served attempts |
| `operational_report_admitted` | boolean |
| `operational_assigned_selector` | production selector |
| `operational_assignment_matches` | boolean |
| `operational_source_selector_matches` | boolean |
| `operational_not_released_shape_valid` | boolean |
| `operational_not_released_authorized` | boolean |
| `operational_attempt_start` | UTC timestamp or null |
| `operational_no_call_evidence_complete` | boolean |
| `operational_paid_core_lower_bound` | charged core units (requests) |

Shared `served_mode`, `marker_written`, `report_written`, `cursor_advance` and `r5_credit` keep the shared registry's meanings. All derived cases have `r5_credit:false`. A marker is rotation evidence, not item completion or service evidence.

## B3 finding map

| Finding | Named cases (`c42-operational-` prefix) |
| --- | --- |
| Day selection (a) | `day-a-enrollment`, `day-a-retention-expiry` |
| Day selection (b) | `day-b-pending-continuation`, `day-b-profile-change-zero-credit` |
| Day selection (c) | `day-c-terminal-next-day`, `day-c-next-not-due` |
| Attempt above 1 / older run exit | `scheduled-attempt-two-clean-exit`, `scheduled-seeded-rerun-clean-exit`, `older-run-clean-exit`, `equal-run-clean-exit` |
| Profile change, zero old credit | `day-b-profile-change-zero-credit` supplies an actual retained complete old-profile page |
| Last-served alternation | `alternate-after-operational`, `alternate-after-seeded`, `only-operational-work`, `only-seeded-work` |
| Work, pause and crash boundaries | `unreleased-seed-does-not-consume-tick`, `currently-paused-seed-does-not-consume-tick`, `work-test-error-serves-other-mode`, `operational-work-test-error-serves-seed`, `marker-without-report-still-rotates`, `crash-after-marker-no-report` |
| N=20 lookup | `marker-valid-at-depth-20`, `marker-valid-at-depth-21-ignored` |
| Forged markers | `forged-marker-wrong-workflow`, `forged-marker-wrong-branch`, `forged-marker-wrong-run`, `forged-marker-payload-run-id`, `forged-scheduled-attempt-two-marker` |
| Spoofed report/artifact, numeric cursor | `spoofed-cursor-report-ignored`, `cursor-numeric-newest-run`, and the `pod-artifact-*` cases below |
| Operational derivation / checks (1)-(3) replacement | `derivation-report-valid`, `derivation-report-caps-mismatch`, `derivation-report-profile-mismatch` |
| Selector authority and text | `selector-private-record-valid`, `selector-control-private-record-valid`, `selector-source-authorized`, `selector-control-source-authorized`, `selector-producer-quiet-day-refused`, `selector-producer-early-control-refused`, `selector-text-does-not-override-record`, `selector-taken-from-text-refused`, `selector-other-record-refused` |
| Selector joins | `selector-capture-fence-mismatch`, `selector-repository-mismatch`, `selector-owner-mismatch` |
| Valid / null / masked / created_at not_released | `not-released-inventory-valid`, `not-released-null-attempt-start`, `not-released-masked-attempt-start`, `not-released-created-at-substitution` |
| Missing identity or call evidence | `not-released-unjoined-attempt-start`, `not-released-missing-independent-calls`, `not-released-missing-time-and-calls` |
| Complete control phase scope | `not-released-control-valid`, `not-released-control-missing-calls`, `not-released-control-before-part-gap`, `not-released-control-after-report-gap` |
| Offline replay boundary | `not-released-replay-inventory-shape-valid`, `not-released-replay-control-shape-valid`, `not-released-replay-partial-shape-refused`, `not-released-replay-assignment-refused` |
| Existing ReportContext previously unused | Every report-admission input and each producer/pod not_released source case uses the unchanged definition |

The view/verdict and reader-binding findings are owned by other slices. This appendix does not claim to close them.

## Exact case index

Every case below is new. No prior catalogue row or member was replaced or removed.

| Case ID | Operation | Components | Expected outcome |
| --- | --- | --- | --- |
| `c42-operational-day-a-enrollment` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-day-a-retention-expiry` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-day-b-pending-continuation` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-day-b-profile-change-zero-credit` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-day-c-terminal-next-day` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-day-c-next-not-due` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-scheduled-attempt-two-clean-exit` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-scheduled-seeded-rerun-clean-exit` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-older-run-clean-exit` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-equal-run-clean-exit` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-alternate-after-operational` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-alternate-after-seeded` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-only-operational-work` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-only-seeded-work` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-unreleased-seed-does-not-consume-tick` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-currently-paused-seed-does-not-consume-tick` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-work-test-error-serves-other-mode` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-operational-work-test-error-serves-seed` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-marker-valid-at-depth-20` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-marker-valid-at-depth-21-ignored` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-forged-marker-wrong-workflow` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-forged-marker-wrong-branch` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-forged-marker-wrong-run` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-forged-marker-payload-run-id` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-forged-scheduled-attempt-two-marker` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-marker-without-report-still-rotates` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-crash-after-marker-no-report` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-spoofed-cursor-report-ignored` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-cursor-numeric-newest-run` | `operational_derivation` | `runtime` | `accept` |
| `c42-operational-derivation-report-valid` | `operational_derivation` | `producer`, `replay` | `accept` |
| `c42-operational-derivation-report-caps-mismatch` | `operational_derivation` | `producer`, `replay` | `reject` |
| `c42-operational-derivation-report-profile-mismatch` | `operational_derivation` | `producer`, `replay` | `reject` |
| `c42-operational-pod-artifact-valid` | `operational_derivation` | `pod` | `accept` |
| `c42-operational-pod-artifact-wrong-repository` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-wrong-workflow` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-wrong-branch` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-wrong-event` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-unverified-revision` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-attempt-two` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-expired` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-artifact-seeded-report-name` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-day-artifact-other-run` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-pod-day-acquisition-root-mismatch` | `operational_derivation` | `pod` | `reject` |
| `c42-operational-selector-private-record-valid` | `private_selector_assignment` | `producer`, `pod`, `replay` | `accept` |
| `c42-operational-selector-control-private-record-valid` | `private_selector_assignment` | `producer`, `pod`, `replay` | `accept` |
| `c42-operational-selector-source-authorized` | `private_selector_assignment` | `producer` | `accept` |
| `c42-operational-selector-control-source-authorized` | `private_selector_assignment` | `producer` | `accept` |
| `c42-operational-selector-producer-quiet-day-refused` | `private_selector_assignment` | `producer` | `reject` |
| `c42-operational-selector-producer-early-control-refused` | `private_selector_assignment` | `producer` | `reject` |
| `c42-operational-selector-text-does-not-override-record` | `private_selector_assignment` | `producer`, `pod`, `replay` | `accept` |
| `c42-operational-selector-taken-from-text-refused` | `private_selector_assignment` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-selector-other-record-refused` | `private_selector_assignment` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-selector-capture-fence-mismatch` | `private_selector_assignment` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-selector-repository-mismatch` | `private_selector_assignment` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-selector-owner-mismatch` | `private_selector_assignment` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-not-released-inventory-valid` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-null-attempt-start` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-masked-attempt-start` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-created-at-substitution` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-unjoined-attempt-start` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-missing-independent-calls` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-missing-time-and-calls` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-control-valid` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-control-missing-calls` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-control-before-part-gap` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-control-after-report-gap` | `not_released_evidence` | `producer`, `pod` | `unserved` |
| `c42-operational-not-released-replay-inventory-shape-valid` | `not_released_evidence` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-not-released-replay-control-shape-valid` | `not_released_evidence` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-not-released-replay-partial-shape-refused` | `not_released_evidence` | `producer`, `pod`, `replay` | `unserved` |
| `c42-operational-not-released-replay-assignment-refused` | `not_released_evidence` | `producer`, `pod`, `replay` | `unserved` |

## Structural check

Run once for this slice:

```sh
# From the extracted bundle root:
uv run --with jsonschema==4.25.1 --with rfc8785==0.1.4 python validate-integration-catalogue-v2.py integration-catalogue-v1 operational-format-cases.json
```

A pass proves schema structure, canonical wrapper bytes, local references, registered observation types, ordered expected reasons, component sets and exact-byte digests only. The expected branch choices, source/binding decisions and reasons above were derived from the fixture inputs and cited API42 clauses. No semantic executor, product producer, pod validator, consumer or runtime was run.
