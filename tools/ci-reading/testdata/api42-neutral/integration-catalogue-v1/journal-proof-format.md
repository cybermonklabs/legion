# API42 journal and census inner formats, revision 1

## Status and boundaries

This appendix defines actual JSON Schemas, not future format work:

| File | Exact schema identifier | Revision | Required root fields | Local definitions |
| --- | --- | --- | --- | --- |
| `census-proof.schema.json` | `https://schemas.example.invalid/legion/api42/integration/v1/census-proof.schema.json` | 1 | 18 | 27 |
| `verification-part.schema.json` | `https://schemas.example.invalid/legion/api42/integration/v1/verification-part.schema.json` | 1 | 19 | 8 |
| `combined-day-input.schema.json` | `https://schemas.example.invalid/legion/api42/integration/v1/combined-day-input.schema.json` | 1 | 15 | 1 |

All three use JSON Schema draft 2020-12. Each root has `schema_id` equal to its schema identifier and `schema_revision:1`. Every newly defined object lists its required properties and sets `additionalProperties:false`. Only the existing API42 matrix value uses `common.schema.json#/$defs/JsonValue`.

The census and verification schemas define inner acquisition parts. They change no public API42 report, execution, part, population or index type. In particular, `index.parts` remains an ordered array of `{name,digest}`. A public byte locator remains `{run_id,run_attempt,member}`. Each bound locator uses `common.schema.json#/$defs/BoundArtifactMember`, exactly `{payload,digest}`. Neither inner-part schema contains private `EvidenceRef` values, Dispatch links, issue keys, private request identifiers or a containing-index digest. The separate Combined day schema defines a private conformance input only. Its receipt and artifact EvidenceRefs never enter a public inventory artifact.

The mode values are exactly `seeded` and `operational`. `operational_inventory_day` is the execution kind used in API42's operational digest derivation. It is not a mode-marker value.

No real capture, equality result, measured price, service result or numerical proof accompanies these definitions. A parent-owned fixture that uses them must be labelled **DERIVED synthetic**. Synthetic identifiers, hashes and source bytes establish no real-run fact. Future real captures must retain their actual source, call and provenance evidence. Schema validity, asserted states, hashes and signatures never replace that evidence.

Authority: API42 Physical request and page rows, Data closure, journals and view binding, Operational scheduled execution, and One own-token inventory. The delivery decision is `dispatch://ACME-1012/comment/d5d22750-5617-538d-8a33-e65055fc4446`. The approved producer specification is `dispatch://ACME-1012/spec`; the checks are `dispatch://ACME-1012/artifact/verification-md`.

## Supplier, readers and publication

**Supplier.** ACME-1012's separate S2b delivery supplies these payloads through the shared reader's existing acquisition-and-normalization component. Each repository run uses its own `GITHUB_TOKEN`. Census metadata, log verification, artifact recovery, redirects and retries are paid control work. They use the pinned existing `reader_invocations` families and recovery expansions. These formats authorize no new endpoint, collector, CountRule, family root, workflow, allowance or credential.

**Readers and checks.**

| Reader | Required check and boundary |
| --- | --- |
| Shared seeded and operational reader | Applies J01–J28 before journal finalization, progress reuse or terminal selection. Both modes use the same census closure predicate. |
| Private manifest producer | Applies J01–J28 to supplied own-token artifacts before exported priced or served claims. It checks source-to-production assignments and the independent run/call joins. It makes no census population read. |
| Pod accepting production evidence | Applies J01–J28 to downloaded artifacts. Bounded artifact and run/attempt metadata calls check provenance under its actual budget. It reads neither population nor job logs. |
| Request-coverage reader/exporter | Verifies the existing `request_inventory_view.inventory_ref`, then consumes the same raw acquisition and matched recorder observations. The view itself proves no request coverage. |
| Day-verdict reader | Checks the same acquisition/root/result and independent receipt, identity, lane and source proofs. Journal UNKNOWN does not decide the R7 data verdict. |
| `c-inventory-protocol` | Exercises the ordered predicates across producer, own-token reader, pod and replay. Parent-owned conformance cases supply complete expected outcomes. |
| `c-inventory` | Checks B0, exhaustive discovery, raw attempt mapping, source equality and own-token evidence on the recorded sample. |
| `c-production` | Checks the correctly provenanced default-branch schedule/attempt-1 surface and the separate consecutive-two-day obligation. Synthetic or push-branch inputs cannot substitute. |
| Replay | Checks closed shapes, retained digests, its existing source/event joins, releases, ownership and validated assignments offline. It does not prove actual GitHub run/attempt/no-call facts or read GitHub or logs. No new trusted-authority flag is introduced. |

**Publication.** Publish both schemas, this appendix, `common.schema.json` and the parent-owned corpus in this issue's architect-reviewed `api42-integration-catalogue` bundle. The parent inserts the actual immutable published artifact/version and byte digests after upload. No artifact identifier or version is guessed here. Consumers pin that exact bundle version and resolve relative schema references only inside it. They do not retrieve the example-invalid schema host. A changed definition requires another reviewed fixed bundle version, not an in-place reinterpretation.

Future captured payloads remain in their API42 artifact routes below. Private `population.coverage_ref`, schedule evidence or invocation-row evidence may name an immutable capture bundle. The proof must not contain the digest of that containing private EvidenceRef, population or itself.

## Artifact routes and deterministic members

Let `C` be the 64 lowercase hexadecimal characters of `claim.claim_digest`. Render every run ID and attempt without leading zeros. Let `P` be empty for an operational artifact and `inventory/<item_id>/` for a seeded artifact. The existing opaque `item_id` remains the assigned API42 item ID. It must satisfy the existing source-free, safe-member requirements. Do not replace it with source text.

| Bytes | Artifact and member |
| --- | --- |
| Operational report | Existing artifact `ci-operational-inventory-report`, member `reading-run-report.json` |
| Operational index | Existing artifact `ci-inventory-day-<YYYY-MM-DD>`, member `index.json` |
| Seeded report | Existing artifact `reading-run-report`, member `reading-run-report.json` |
| Seeded index | Same `reading-run-report` artifact, member `inventory/<item_id>/index.json` |
| Census part | Same acquisition artifact as its index, member `<P>proof/census/<C>/<run_id>-<run_attempt>.json` |
| Verification part | Same acquisition artifact as its index, member `<P>proof/verification/<C>/<run_id>-<run_attempt>.json` |
| Newly retained raw metadata response | Same acquisition artifact as its index, member `<P>proof/source/<raw-byte-sha256-hex>.bin` |

The date is the production `read_day.start` UTC date. The run/attempt in each proof filename is `produced_by.run` or `verifier.run`. Raw metadata names use the exact raw byte digest, not a normalized JSON digest. No raw archive, job-log file, recorder line or diagnostic output becomes an artifact member. `download_digest`, `log_digest` and recorder digests are derived witnesses only.

List each newly retained proof and raw-source member in that index's existing `parts`. Use the member's exact SHA-256. Order `parts` by unsigned UTF-8 member-name bytes, without duplicates. Recompute the existing `index.source_digest` over its RFC 8785 canonical manifest. Do not change that manifest's API42 meaning. A reference to older retained bytes keeps the older run/attempt/member and digest. It does not copy bytes or grant another acquisition's progress. Every referenced older member must still be available and independently artifact-bound when consumed.

A proof never points to its containing index. A current target summary uses `part:null`; the current part is already the loaded subject. Historical summaries bind their earlier verification part. `previous` binds the preceding census or verification part, never the current one. Census exclusions inline their phase proof. They must not point to a verification part that points back to that census. These rules prevent digest cycles.

## Field meanings and digest projections

The two JSON files are the complete field/type definitions. All properties are required, including nullable evidence. Arrays may be empty where no fact is known. Empty arrays do not prove empty scope. Unknown timestamps, counts, evidence or identities remain explicit null where the schema permits null. A missing source cannot be replaced by an asserted `closed`, `verified` or `complete` value.

`binding` has nine fields. Its acquisition, root, data result, repository, production selector, profile and workflow stay fixed within a claim. The result may be null only while unsupported. Active positive verification requires a non-null, recomputed data result. `producer_revision` identifies this part's executed reader commit. `reader_source_digest` hashes its released reader bytes, identified by `PhaseProof.reader_release`. A retained source-contents metadata response may identify those bytes by its exact base64 content and decoded source digest; verify both the raw response digest and the decoded source bytes. Verify each historical part and phase against its own executed revision. A later compatible release may continue the same claim only when its source proves the same pinned profile and phase invariant. A profile change still creates another execution with no old credit.

`claim` has exactly `{claim_digest,first_verifier,fence}`. `fence` is the start of the first verification attempt, not the root report time, run creation time or final assertion time. Its first phase proof persists that instant. All later parts retain the same value. The first verifier is excluded from predecessor targets.

Use `H(x) = "sha256:" + lowercase_hex(SHA256(RFC8785(x)))`. Use `B(bytes)` for the same prefix and hash over exact bytes.

| Field or identity | Exact input |
| --- | --- |
| `claim.claim_digest` | `H({schema_revision:1,mode,subject,first_verifier:claim.first_verifier,fence:claim.fence})`, where `subject` is exactly `{acquisition:binding.acquisition,result_digest:binding.result_digest,repository_id:binding.repository_id,read_day:binding.read_day,capture_at:binding.capture_at,query_profile_digest:binding.query_profile_digest,workflow_path:binding.workflow_path}` |
| Range key used by `parent` and `children` | `H(range.connection)` |
| `Cause.cause_digest` | `H({claim_digest:claim.claim_digest,subject:cause.subject})` |
| `SourceRead.read_digest` | `H({scope,request,family_id,request_shape_digest,started_at,completed_at,outcome,http_status,raw_digest})`, where `raw_digest` is `raw.digest` or null |
| `item_requests_digest` | `H()` of the unchanged report entry's entire ordered `inventory.requests` array |
| `LogRead.witness_digests` entry | `H()` of its `JobWitness` with `evidence` and `reused_from` omitted, and with `inventory_join.sources` omitted |
| `SourceSlice.value_digest`, empty pointer | `B()` of the referenced member's complete raw bytes |
| `SourceSlice.value_digest`, nonempty pointer | `B()` of the selected raw JSON value's exact token span, excluding surrounding whitespace |

Resolve a `SourceSlice.pointer` as RFC 6901 after rejecting duplicate JSON keys and malformed UTF-8. Use a lossless source parser. Do not round numeric GitHub IDs through a floating-point value. JSON-pointer array indices use canonical non-negative decimal syntax. The token-span rule preserves source bytes, including IDs above 2^53. Normalization extracts canonical decimal-string identities through the pinned API42 source template. The raw member digest and selected-value digest must both match.

A `SourceSlice` selects retained raw metadata, not recorder lines, a job log, an archive or a per-request trace. Each slice must identify the actual metadata field used by the asserted identity, count, time or scope. Apply the pinned source template to those bytes. The source/template revision must match the family and released reader. A pointer to another assertion of the same claim is not independent evidence. A manifest row, hash, signature or boolean alone is insufficient.

Recorder `observation_digest` keeps API42's exact normalization: omit `written_at`, normalize nullable columns, stringify INT64 values, normalize UTC timestamps to six fractional digits, deduplicate by observation ID and sort by observation-ID bytes. The close digest covers acknowledged prior observations and excludes the close itself. `close_observation_digest` adds the proof wrapper's `sha256:` prefix to that recorded hexadecimal value. `recomputed_observation_digest` independently computes the same digest. The raw record is not rewritten or exported. `job_open_digest` and `job_close_digest` hash their normalized logical observation objects.

`EvidenceJoin` is exactly `{source_rows,witness_digests}`. `source_rows` contains metadata `SourceSlice` values. Each `witness_digests` entry hashes the existing `JobWitness` projection defined above. `Invocation.call_sources`, `SourceRead.call_sources`, `PhaseProof.call_sources` and `PhaseProof.control_tail_sources` also contain those witness digests, not metadata slices or recorder rows. Resolve them to retained derived `JobWitness` values, then check the corresponding `LogRead` digest, request IDs, held jobs, counts and independent source joins. A digest alone gives no positive credit.

`verification-part.jobs` can retain a separately owned control-job witness as well as predecessor item-job witnesses. A control witness does not add a predecessor target or recursive item-log obligation. `progress.verified_jobs` and `progress.pending_jobs` are the unions of the corresponding predecessor targets' job arrays. Control witnesses instead support the invocation, source-read and current/final control-tail bindings. They never complete an item journal from its own report.

The derived producer cases supply normalized synthetic recorder inputs as separate `producer_source` documents under `controlled-inputs/`. Those documents are not public inventory members. Their logical observations determine the unexported log/archive digests and the existing `JobWitness` counts. The public proof retains only those derived witnesses and digest/count bindings. Only raw metadata uses `proof/source/<raw-sha256>.bin`; there is no public raw-journal route.

### Canonical order

1. Order runs, attempts and targets by numeric run ID, then numeric attempt. Order jobs additionally by numeric job ID.
2. Order families by `family_id` UTF-8 bytes. Order connection roots by unsigned RFC 8785 UTF-8 bytes.
3. Order pages by family, connection and numeric zero-based index. REST page `n` has index `n-1`.
4. Order ranges by connection bytes. A range's `children` follow increasing start and end instants. Wire overlaps remain explicit.
5. Order attempt traversals by numeric run ID. Order attempt numbers numerically and their pages by index.
6. Order requests by numeric run, numeric attempt, job-instance bytes and numeric request sequence, as API42 requires.
7. Order source reads with known request identity by that request order. Place unknown-request reads afterward, ordered by `read_digest` bytes.
8. Order causes by `cause_digest` bytes. Order historical attempts by actual verifier run/attempt. Current cause processing follows cause order.
9. Order source slices by locator run/attempt, member bytes, pointer bytes and value digest. Order exclusions by run/attempt, then kind bytes.
10. Order all set-valued arrays by their key above, or by unsigned UTF-8 bytes for plain strings and digests. Reject duplicate keys.

Connections are nested JSON arrays, not strings containing JSON. They use API42's exact range, run, attempt, check-suite, job and invocation roots. Attempts inside a root are decimal strings. RunAttempt objects retain the existing integer `run_attempt`. Matrix remains recursive JSON. Normalize range endpoints to UTC with exactly six fractional digits before connection encoding. Preserve the source's actual closed/half-open wire convention and paid boundary overlaps.

### Semantic progress, not artifact changes

The validator constructs a set of validated progress facts. A fact is `[kind,key_digest,value_digest]`. It sorts facts by kind bytes, key digest and value digest. `before_progress_digest` and `after_progress_digest` are `H()` of that ordered set before and after the actual cause attempt. Each digest uses the same fixed claim. References, capture timestamps, artifact names and source-byte churn are excluded from the fact values.

| Fact kind | Key hashed by `key_digest` | Normalized value hashed by `value_digest` |
| --- | --- | --- |
| `boundary` | `["boundary",repository_id,workflow_path]` | `{at,method,retained_from}` after independent whole-history/checkpoint proof |
| `range_split` | `["range_split",connection]` | `{split_at,children,source_count}`, with `children` expanded to their ordered connection roots |
| `range_page` | `["range_page",connection,index]` | `{requested,next,source_count,row_count,run_ids}`, with source-proven numeric run-ID order |
| `run_identity` | `["run",run_id]` | `{run_id,created_at,workflow_path,status}` extracted from retained source |
| `attempt_identity` | `["attempt",run_id,decimal_run_attempt]` | `{run,run_started_at,completed_at,membership}` for the needed fixed-snapshot identity/time mapping |
| `exclusion` | `["exclusion",run]` | `{run,kind}` after the independent exclusion predicate passes |
| `cause_resolution` | `["cause_resolution",subject]` | The ordered underlying fact-key digests that satisfy that cause's closure predicate |

A new fact counts only when it closes a required part of that cause's finite traversal, identity, attempt or exclusion proof. A new valid child partition can count. A non-progressing split cannot. A deleted candidate can become newly known without closing its deletion cause. An immutable required source field changing from unknown to proven can count. An unrelated mutable completion timestamp cannot.

`advances` is exactly the newly validated relevant fact set. Each historical cause attempt must reconstruct against its earlier retained part and source bytes. Successful progress is never a failure, even across three or more served runs. A duplicate response, locator change, new upload time, changed irrelevant bytes or repeated known fact is not progress. Without actual new progress, an actual attempted cause records `failure`. A no-attempt or budget-paused run records no cause attempt.

## Ordered semantic checks

Run J01 through J28 in this order. Stop positive credit at the first failed prerequisite. Preserve every observed paid request and correct retained data byte. Continue deriving missing-evidence outcomes without inventing zero costs. Missing evidence is not malformed demand. Apply API42's existing invalid-shape/binding rules to contradictory supplied shapes and assignments.

**J01 — Resolve the fixed format.** Resolve both schemas and common definitions from the exact reviewed catalogue version. Check the schema identifier, revision and closed shape. Do not use a schema-only pass as source proof.

**J02 — Check the unchanged route.** Find the index through the existing report identity and assigned item. Verify its artifact provenance, every part digest, member uniqueness and existing source manifest. Reject private fields, standalone proof artifacts, extra report/index members and a public EvidenceRef.

**J03 — Check production provenance.** The producer and pod join the actual repository, workflow, branch, source commit, run and attempt. Operational production requires schedule/attempt 1 on the pinned default-branch workflow. A seeded continuation requires the existing validated assignment and report chain. An artifact name alone proves none of these facts.

**J04 — Bind the immutable subject.** Match every binding field to the report, assigned selector, existing `request_inventory_view.inventory_ref` and raw acquisition. Recompute execution, part, connection and result digests under API42. Require one root and no fork. No profile, execution, root or mode transplant receives progress.

Admit a supplied journal-verification claim only after data closure: the bound data frontier is closed, its required pages are complete, and its non-null result digest recomputes for the acquisition. A claim supplied while data remains open or its result is null is a contradictory claim/fence assignment. Reject it at J04 before pinning a verifier or admitting census/target progress. It earns no verification failure count, journal terminal state or cursor advancement. This does not reject a public unfinished-data report with `result_digest:null`: that report remains in the data phase and its lawful continuations must attempt pending units under API42's caps, pause and deadline rules. Data must close before a new claim/fence is admitted after reopening too.

**J05 — Pin the first verifier.** Recompute the claim digest. Load the first verifier's retained part and phase inputs. Prove its verification-start instant through the released path and actual attempt evidence. Persist that fence unchanged. Never use the root run ID as a discovery cutoff. Exclude the first verifier from predecessor targets.

**J06 — Check source extraction and calls.** Verify every BoundArtifactMember and SourceSlice against independently retained bytes. Join the asserted source field to its actual scope and actual physical request where required. Check family, request shape, run/attempt, timestamps, status, redirects and retries. An uninstrumented client cannot invent an ObservedRequestId.

**J07 — Prove B0.** Independently prove the complete repository-history boundary or a complete checkpoint with retained history through the fence. Check `history_boundary.at`, `retained_from` and source scope. The earliest declared range, repository age alone or a 30/35-day assumption cannot establish B0.

**J08 — Cover the fixed snapshot.** Cover the actual repository and pinned reader workflow from B0 through the claim fence. Include pre-root failed/unreported calls, out-of-chain possible callers and reruns of old run IDs. A source timestamp whose precision cannot prove exclusion stays relevant or unresolved. Prove actual irrelevance before dropping any candidate.

**J09 — Check source-read timing.** Every closing census source read starts at or after the pinned fence and retains that same `scope.fence`. Later reads can finish the proof without moving it. Reuse earlier acquired metadata only when its actual read scope, fence and fields cover this fixed snapshot. Older immutable B0 evidence may support bootstrap, but cannot close later enumeration.

**J10 — Check creation ranges.** Match RangePolicy to the pinned existing family. Prove the wire bound convention. Cover all declared slices without gaps. Request the first page even for an empty slice. Pay every capped subdivision probe. Split at the integer-second midpoint and retain both child wire scopes. Preserve paid overlap before ID deduplication. A one-second over-limit range cannot close.

**J11 — Check range pages and counts.** Match each complete page's read digest, raw bytes and extracted rows. Follow its verified next token. Require terminal last pages, uncapped source counts and matching wire row counts for every leaf interval. Count leaf page one once. Pending, failed, truncated, missing, ambiguous or partial-error pages never close a range.

**J12 — Check every attempt traversal.** For each retained candidate run, prove every required attempt and its actual attempt-scoped mapping. Check terminal pages or complete source enumeration, source counts and maximum-attempt coverage. Never infer older attempts from latest-run state. Do not compare differently timed attempt counts to prune raw pages.

**J13 — Reconcile source identities.** Join `runs`, `attempt_traversals` and `attempts` bidirectionally to retained raw metadata. Preserve failed, cancelled, deleted, inaccessible and unreported candidates. Every possible item caller becomes a target or an explicit unresolved census cause. A deletion, missing mapping or unresolved ambiguity prevents closed census.

**J14 — Validate exclusions.** A no-item-call exclusion needs independent source and complete call evidence for that exact attempt. An empty report is insufficient. A verifier-only exclusion needs the released phase path, valid phase inputs and every required retained-byte digest. Source-proven outside-fence membership must also resolve time precision and actual scope. No exclusion is granted by a report's request list.

**J15 — Validate cause addressing and progress.** Recompute cause IDs and all before/after progress digests. Match every advance to that cause and the same fixed snapshot. Attempt a live unresolved cause through its bounded source/proof work in each served same-mode run, subject to caps, pause and deadline. Check each family's per-invocation bound. Do not count successful progress as failure.

**J16 — Derive census terminal state.** Close a cause only from its full source predicate. Mark it terminal-unresolved only after two actual no-progress failures in distinct served runs of that mode, or immediately when no pinned family addresses it. Budget pause and no attempt count zero. A closed census needs all history, ranges, attempts, identities and exclusions proven, with no unresolved cause. Asserted `state` is checked against this result.

**J17 — Establish the predecessor target set.** Derive targets from the fixed census, not the report chain or report request list. Targets equal all still-possible item-caller attempts after valid exclusions. Keep every target explicit as pending, verified or terminal-unresolved. Do not recursively add post-fence verifier-only attempts whose path proof passes.

**J18 — Select and bound predecessor work.** Select the oldest numeric run/attempt that is neither verified nor twice failed. Attempt that target at most once in the invocation. `target_attempts` has at most one entry. Attempt at most one predecessor archive and one fallback for one selected job that no archive holds. An archive is not requested again when that would reread a verified job. Retries and API redirects remain separately evidenced bounded control requests.

**J19 — Verify job witnesses.** Join archive contents by `job_open`, never filenames. Match independent inventory by repository, run, attempt, workflow/caller, rendered job, matrix, runner and start. Require a valid open and acknowledged close, matching request/response counts, last sequence and logical observation digest. Gaps, conflicts, missing responses, missing jobs, collection errors and unacknowledged observations remain unresolved. A gap-free prefix is insufficient. Derive witnesses and hashes without exporting recorder lines.

**J20 — Reuse verified jobs once.** Every relevant job held by a successful archive receives its validation outcome in that attempt. Reuse a verified job's exact retained witness and digest in later parts. Do not read its log again through an archive or fallback. `reused_from` binds an earlier part carrying that same witness. A fallback cannot reread a job held by the acquired archive. Check witness-digest projections and retained accessibility.

**J21 — Derive target outcomes and failure counts.** Successful new job verification is progress, not failure. A target is verified only when every relevant job and item-call join passes. A failure requires an actual target attempt with matching source/call evidence and no successful retained progress. A served run is the complete `(run_id, run_attempt)` pair, independently valid and served in this same mode. Count duplicate records of one pair once. A scheduled re-run is ineligible: it exits with no marker, no report and no work, and counts no attempt. A valid served `workflow_dispatch` seed re-run is a different pair and can count. No-attempt runs and budget-paused runs count no failure. Skip a twice-failed target while later targets progress. No total target or run cap is introduced.

**J22 — Reconcile cumulative progress.** Verify each historical attempt against its earlier digest-bound part. The current summary has `part:null` and must match the current `target_attempts` entry. Historical attempts bind their prior part. Match cumulative verified/pending/terminal target arrays, job arrays and cause arrays exactly. Preserve valid prior witnesses and every unresolved target/cause. A failed or no-report attempt gives no positive verification credit.

**J23 — Prove the zero-item-send phase.** Check the independently released source, verified producer revision, valid part/report inputs and every retained page digest. This path must make zero item sends. Require `phase.observed_item_sends:0` and matching source/call evidence for positive credit. Metadata, log, artifact and upload traffic is control work, not zero traffic. A self-reported zero proves nothing.

**J24 — Handle refetch before sending.** If required bytes are absent, corrupt or require source refresh, invalidate the old claim before any item send. Keep its phase at zero item sends. Reopen data as an explicit later continuation. Record the reopening run/report and every new paid item request. Drop old census/journal closure, not valid paid history. After data closes again, create a new claim and first-verifier fence. `replaces_claim` and `reopen_report` join that transition. Retain the old result only where content and scope still match.

**J25 — Reconcile the unchanged item journal.** Check the existing report chain's requests append-only and byte-equal, including carried rows and earlier failed calls. Match item ownership and actual observations to every physical request. Compute `item_requests_digest` from that existing journal. A later success never removes an earlier paid call. New locators do not change a data result. Missing item observations or charges keep relevant cost UNKNOWN with paid lower bounds.

**J26 — Derive journal completion or UNKNOWN.** Complete requires data closure, the closed fixed census, all targets verified, proven exclusions, matched item calls and a valid zero-send asserting phase. Every positive verifier needs matching source/call evidence and its valid same-mode report. A self-reported part can support only UNKNOWN, never positive journal or service credit. Terminal UNKNOWN requires every target verified or twice failed and every census cause closed or terminal-unresolved. Self-report alone cannot prove the actual failure counts. Check `journal_state` against those predicates.

**J27 — Keep routing, costs and work truthful.** Every actual successful or failed attempt writes the same-mode report and acquisition index when possible. Missing output grants no positive credit. A data-closed unfinalized item stays partial and remains mode work, with pause resources from its next verification attempt. Use unread_reason failed unless budget_paused, timeout or cancelled applies. Terminal journal UNKNOWN stops automatic work for that seeded item and permits operational cursor advancement. It keeps the result, partial/failed outcome and existing weekly unread failure. Independent current/final control-tail evidence and conservative conditional-call bounds remain required for priced or served credit.

**J28 — Preserve the independent R7 data verdict.** A closed raw traversal, matching completed identity sets, and passing receipt, lane and source proofs can prove an R7 data day while journal/cost remains UNKNOWN. Keep correct bytes and the result digest. Do not perform another data acquisition merely to close cost. Data-incomplete days still fail the R7 match. Replay retains the existing 168-hour queue, week deadline, release, ownership and validated-assignment boundaries.

## Required no-credit controls

The parent-owned derived corpus must exercise these controls in both modes where applicable. They are predicate requirements, not claimed real captures or additional cases emitted by this slice.

| Control | Required result |
| --- | --- |
| NC01: Valid schema or asserted closed state without source bytes | No census closure, journal completion or service credit |
| NC02: Missing B0, capped range, truncated page or unfinished attempt mapping | Census remains UNKNOWN |
| NC03: Root-ID cutoff, missed pre-root failure, missed old-ID rerun or out-of-chain caller | No closed census or complete journal |
| NC04: Moved fence, first verifier included, or pre-fence closing reads | No credit for that claim |
| NC05: Empty report used as no-item-call evidence | Candidate remains target or unresolved cause |
| NC06: Other-mode verifier, no-work exit or budget pause counted as failure | Failure count does not advance |
| NC07: One served `(run_id, run_attempt)` pair counted twice toward a target/cause failure limit | Count duplicate records once. Scheduled re-runs are ineligible and produce no marker, report or attempt. No-attempt runs and budget-paused runs do not count. An independently valid served `workflow_dispatch` seed re-run is a distinct pair |
| NC08: Real census progress in three or more runs | Progress remains live, not early terminal UNKNOWN |
| NC09: Duplicate bytes, new locator/time or irrelevant source mutation called progress | No progress fact is added |
| NC10: Persistent target/cause failure in two distinct served same-mode runs | Explicit terminal UNKNOWN, no service credit, later work proceeds |
| NC11: More than one archive, more than one selected-job fallback or repeated target | Invocation violates the verification bound |
| NC12: Verified job reread, archive filename join, missing close or absent whole job | No valid verified-job credit |
| NC13: Failed/no-report/self-reported part offered as positive proof | No complete journal or positive service |
| NC14: Verifier adds an item call under the old claim | Old claim invalid, request remains paid |
| NC15: Refetch without explicit reopening/new fence, or old paid call removed | No progress transplant or closure |
| NC16: Private EvidenceRef/identifier, standalone proof, added report/index locator | Public payload rejected |
| NC17: Inaccessible or corrupt retained page/witness/source | No positive reuse or completion |
| NC18: Missing current/final control-tail evidence or exact-priced conditional fallback | Relevant priced/served proof remains UNKNOWN |
| NC19: Journal UNKNOWN used to discard otherwise proven R7 data | Reject the false coupling and retain the independent data verdict |
| NC20: Terminal seeded UNKNOWN treated as complete or exempt from weekly unread failure | No service or weekly pass |

All real attempt/run/no-call proof remains with the producer and pod. The local `journal_progress` reasons follow the deterministic table below. This operation binds no `proven_service` record and never emits `service_unproven`. The service-binding cases under `population_binding` and the end-to-end replay retain the API42 service checks. Derived journal closure grants no actual R5 service credit. Preserve known paid lower bounds. These inner formats add no public reason value and no replay trust authority.

## Candidate v2 conformance inputs and answers

The comparison registry is `observations/journal.json`, together with `observations/shared.json`. Each row defines a type, unit, input scope and exact computation. Case descriptions and expected observations never select behaviour. `journal_mode` is the immutable acquisition mode; `served_mode` is the mode an examined execution actually serves. A scheduled no-work re-run can therefore have `journal_mode:"seeded"` and `served_mode:"none"`.

For `journal_progress`, select the census and verification documents by role, immutable acquisition and claim. Follow digest-bound historical parts and the explicit invalidation/reopening transition, if supplied. Apply J01–J28 to those inputs, using metadata and the existing derived witness bindings. External `producer_source` logs let a producer check the synthetic witness derivation; they give the pod, replay and runtime no new source-acquisition or live provenance authority. Components that run the same local predicate produce the same complete expected object. Every component reports the journal, census and cost reasons; an independent `r7_complete:true` never suppresses `source_coverage`.

`field_schema` compares only structural acceptance or rejection. Its observations, item states and reasons are empty. Cases 01 and 02 retain that boundary. Cases 39 and 40 are their paired, source-backed semantic positives in seeded and operational mode.

For `weekly_completion`, select the one `operation_input` document whose schema is `operation-input.schema.json#/$defs/WeeklyQueue`; case 31 names it `weekly-queue`. Its week, caps, proven service, explicit primary limits, pace pause, all 168 other-use rows, item releases, physical REST demand and exact per-request charge premise are inputs. There is no unread-work flag. Its reasons come only from that queue computation, not from the other journal documents. Case 31 therefore emits only `unread_at_week_end`, has no item states, and compares `demand_core_requests:1` and `r5_credit:false`. The same item's journal, cost and source reasons are computed separately in journal-only companion case 70.

### Hand-derived journal repairs

| Cases | Input and complete selected result |
| --- | --- |
| 12 | The first two failures are 300/1 and 301/1 for target 100/2. Targets 150/1 and 200/1 remain pending. Thus 100/2 is terminal-unresolved, next target is 150/1, and the journal is incomplete, not terminal |
| 13 | Served `workflow_dispatch` seeds 300/1 and 300/2 are two valid pairs. Both fail 100/2. Its failure count is 2, it is terminal-unresolved, and next target is 150/1 |
| 41 | Scheduled re-run 300/2 writes no marker or report and makes no attempt. Only 300/1 fails 100/2. Failure count is 1 and next target is still 100/2 |
| 14 | The missing history-boundary cause is explicit. Its failures in 300/1 and 301/1 make it terminal-unresolved. Target 100/2 is twice failed; 150/1 and 200/1 are verified. No live target or cause remains, so journal proof is terminal UNKNOWN |
| 15, 35, 36 | The first three served runs each add a required identity for attempts 777/1, 777/2 and 777/3; each contributes zero failures. Run 303 adds attempt 4. Retained whole-history and terminal creation-range metadata prove the fixed census, including the root and every candidate. Runs 303–307 verify target 200/1 and 777/1–4 in numeric fence order, once each. Finalizer 307 sends no item request. The census closes from sources and `journal_complete` is true |
| 31 | The week is 2026-12-01T00:00:00Z through 2026-12-08T00:00:00Z. Item-1 releases at 2026-12-04T00:00:00Z and needs one charged core request and zero GraphQL points. Both limits are 5000, both pace pauses are 4000, and both caps and proven service are 1000. Every hourly other-use row is `{core:4000,graphql:0}`. Core headroom is `max(0,floor((4000-4000)/2))=0` in all 168 hours. Completed core is 0, unread core is 1, and the queue emits only `unread_at_week_end` with outcome fail. Case 70 carries the item's separate journal reasons |
| 32 | The unaddressable history-boundary cause and twice-failed targets make the journal terminal UNKNOWN, with `cost_unknown` and `source_coverage` for item-1 |
| 33 | Independent receipt/lane/stream proofs and B0-through-capture inventory prove the R7 data day. That B0 is also known to the journal. Its later, first-verifier-fence creation range fails in served pairs 300/1 and 301/1, while every log target is twice failed. Thus `r7_complete` is true beside terminal journal/cost UNKNOWN and the same two journal reasons |
| 37, 38 | Two imported records refer to one physical served pair 300/1. They count one failure, not two |

### Mandatory no-credit controls

Each pair below runs the same local predicate in seeded and operational mode. Every negative starts with the complete same-mode source history, then changes the named prerequisite. Reject cases compute no journal completion from the rejected final assertion. Missing current/final control-tail evidence does not undo an independently complete item journal.

| Control | Seeded / operational cases | Result |
| --- | --- | --- |
| NC05 | 42 / 55 | Empty self-report cannot exclude 777/4 without independent whole-job/call proof; it stays pending |
| NC09, duplicate response | 43 / 56 | The response for an already proven identity is repeated; no new fact, one no-progress failure |
| NC09, locator change | 44 / 57 | Identical response bytes at a new locator add no progress |
| NC09, irrelevant bytes | 45 / 58 | An unrelated updated timestamp changes raw bytes but no required normalized fact |
| NC12, reread | 46 / 59 | An archive rereads a previously verified root job; reject |
| NC12, filename join | 47 / 60 | The archive filename matches but `job_open` names another run; no verified-job credit |
| NC12, missing close | 48 / 61 | A gap-free request prefix without acknowledged `job_close` does not verify the job |
| NC12, missing whole job | 49 / 62 | A successful archive without the independently inventoried job gives no job credit |
| NC15, removed paid row | 50 / 63 | Dropping the old root request violates append-only history; reject |
| NC15, refetch without reopening | 68 / 69 | A paid refetch under the old live claim, without explicit reopening and a new fence, gives no closure; reject |
| NC17, unavailable bytes | 51 / 64 | Required retained page bytes are absent, so no positive reuse or journal completion |
| NC17, corrupt bytes | 52 / 65 | Required retained page bytes do not match their bound digest, so no positive reuse or completion |
| NC18, missing final tail | 53 / 66 | `journal_complete` stays true, but missing final control-tail proof keeps priced/served proof UNKNOWN |
| NC18, exact conditional call | 54 / 67 | An exact conditional-fallback count cannot replace its evidenced upper bound; priced/served proof stays UNKNOWN |

All 72 rows remain DERIVED synthetic fixtures. Neither their hand-derived answers nor a structural validator pass is an execution result, a real source-completeness certificate, measured price, actual service or R5 authority.

## Journal comparison and reason predicates

### Observation and item-state projections

Every non-reject `journal_progress` case compares `journal_complete`, `journal_mode`, `r5_credit` and `result_digest`. A registered optional observation name selects only a comparison projection. Its expected value never selects inputs, an algorithm, a reason branch or source qualification. All operation outcomes and reasons are compared in full. A single `combined-day-input.schema.json` document selects the Combined day variant; the presence or expected value of `r7_complete` does not select it.

For a non-reject journal computation, `item_states` has exactly one row for the acquisition's opaque item ID. Derive complete only from data closure and J26 journal completion, not from cost or service flags. An item with paid requests or begun acquisition is partial until those predicates pass. A valid never-started item remains not_started. A rejection has no admitted item result and therefore has `item_states:[]`; cases 04, 07, 26, 27, 29, 46, 50, 59, 63, 68, 69 and 72 use that projection. `weekly_completion` has empty item states.

`observed_core_requests` has whole-acquisition scope in this operation. Form the union of every independently retained acquisition-owned physical REST identity in the digest-bound report/index/proof/source history: item requests, census metadata reads (including each actual `raw_sources[].request`), verification/archive/fallback reads, and recovery, redirect, retry, upload and control-tail calls. Deduplicate the complete run/attempt/recorder request identity across retained copies; unused conditional upper-bound slots are not actual calls. Distinct failed calls, retries and refetches still count. Cases 26 and 27 include item 200/1, census 300/10 and verifier 300/20 and 300/21, giving 4. Cases 37 and 38 include item 200/1, census 300/10 and verifier 300/20, giving 3; importing any retained copy twice adds no identity. The shorthand names their existing complete request identities, not new ones. Rejection does not erase an independently retained physical request or its charge; missing ownership/charge/coverage stays UNKNOWN.

### Journal reasons

Apply the following table to the supplied acquisition history. These are necessary-and-sufficient conditions in this local adapter, not caller flags or values read from `expected`. Let J be journal completion computed from J01–J26, including the independently derived census and target set. Let S mean that all required source predicates hold: the fixed census is source-closed; every required repository, identity, attempt, fence, exclusion, released zero-send path and retained data/source byte join is proven; and any supplied Combined day input passes its receipt, lane, stream and source-traversal predicates. Call records and charges belong to the cost predicate, except that a conflicting job/run identity is also an unproved source join.

| Reason | Exact condition for one acquisition item |
| --- | --- |
| `demand_invalid` | A supplied shape, immutable binding, claim/fence, digest assignment, invocation bound, append-only history or other contradictory semantic assignment is refused before an item computation. Emit this reason once for the acquisition item, outcome reject, and no item states. Stop this table; do not also emit cost/source reasons from the refused input |
| `cost_unknown` | No such rejection, and at least one of: J is false; a physical item/control call lacks its unique owner, matched complete call evidence or justified charge/bound; the finite invocation/control/recovery count is unproved; or current/final control-tail evidence is missing or uses an exact conditional-call count instead of its evidenced upper bound. Emit once even when several conditions fail |
| `source_coverage` | No such rejection, and S is false. An open or terminal-unresolved fixed census, omitted possible caller, unproved identity/attempt/exclusion/phase path, ambiguous job/run join, unavailable/corrupt required data or source byte, or failed required Combined day receipt/lane/stream/traversal predicate makes S false. A missing close, missing whole job log or unknown charge alone is a call/cost gap, not a second source gap when independent metadata and data-source predicates all pass |
| `service_unproven` | Never emitted by `journal_progress`: no proven_service record is bound by this adapter. Service remains checked by the service-binding cases and end-to-end replay |
| Any other API42 reason | Not emitted by this journal adapter. In particular weekly unread reasons belong only to `weekly_completion` |

Sort and deduplicate those item reasons by the shared ordering. Apply the full served-pair and terminal predicates unchanged: a live target or cause prevents terminal UNKNOWN. Cases 12 and 13 both have J false and S false and therefore both emit exactly `[cost_unknown item-1, source_coverage item-1]`. The complete source/call positives 15, 35, 36, 39 and 40 emit no reasons. Missing-close/whole-log cases 48, 49, 61 and 62 and control-only gaps 53, 54, 66 and 67 emit only `cost_unknown`. Filename identity conflicts 47 and 60 also emit `source_coverage`. Other non-reject incomplete/terminal journal cases in this slice fail both predicates. All derived cases retain `r5_credit:false`.

## Combined day private input

### Scope and actor boundary

`combined-day-input.schema.json` is a closed private adapter for the current API42 One own-token inventory and Combined day verdict. It adds no public field or acquisition. Cases 33, 71 and 72 use producer, pod and offline replay only. The own-token runtime neither acquires nor reads Dispatch receipt, lane or stream data. Raw inventory metadata remains in the same digest-bound acquisition as both paid views.

The input binds the exact repository/day/capture, pinned workflow/source revision and canonical inventory reference. `day_file_ref` binds the retained day file; coverage binds its independent scope, listing, GUID, policy and receipt evidence; `inventory_artifact_ref` binds an immutable artifact manifest. `inventory_index_member` locates that artifact's existing index and `inventory_index` is its exact decoded value. Private duplicate values must equal their independently bound source documents. A supplied receipt or traversal flag alone is not proof.

### Combined day predicate

1. Resolve every descriptor, EvidenceRef and BoundArtifactMember to its exact retained bytes. Recompute EvidenceRef digests as H(files). Verify the artifact's repository, schedule/attempt-1 provenance, workflow and source revision, the operational execution derivation, acquisition/root/result scope and the equality of both inventory views. Check the existing fourteen-field index, unique ordered same-artifact parts and `source_digest=H(index.parts)`. The index is not its own part.
2. Derive required receipt history as `[D.start-12 hours,capture_at)`. Require ordered listed intervals covering that whole history without gaps. Verify each final source listing scan starts at or after capture, exhausts its pages and uses the same repository/App scope. The scope records configured subscribed event types as of capture only. It is not an App-subscription-continuity certificate, and no continuity requirement is added.
3. Recompute expected GUIDs from the complete listing certificates and receipt GUIDs from acknowledged retained CI observations. Count each GUID once; preserve domain conflicts, unknown repository identity, unresolved/expired relevant GUIDs and evidence expiry as incompleteness. Every expected GUID needs its retained observation, and every counted observation must belong to the expected set. Counts alone do not pass. Hash sorted unique UTF-8 GUIDs joined by newline with no final newline; the empty set hashes empty bytes, not JSON `[]`.
4. Verify effective publisher-enabled and publisher-lane-protected policy through D from retained `ci-coverage-policy` premises: applied listener and broker/static-grant revisions, measured transition time and effective authorization probes. A missing/stale record, rollback or unprotected interval fails receipt qualification. `enabled_since` is generic publisher enablement, not the App's Active flag. These checks introduce no broker endpoint or stronger direct-publish trust boundary.
5. Verify stable stream identity and retained first/last sequence/time bounds, upper sequence and completed read. Every required observation's sequence, acknowledgement, payload digest, repository, kind/action and GUID must match the retained stream evidence; required expired or absent messages fail. Preserve the existing shared-host trust limitation.
6. Derive receipt-side completed job and attempt identities and all grouping/sum inputs from retained compact completed observations. Job completion uses workflow_job.completed_at; attempt completion uses the retained completed workflow_run updated_at, not a later mutable API timestamp. Retain check_run_url and parse its check ID independently of job_id. Invalid labels, missing joins or unproved grouping/duration fields prevent completeness. Recompute the day-file identity count/digest pairs from the full source sets. Canonical identity arrays contain positive decimal strings, are sorted by their UTF-8 encodings and are newline-joined without a terminal newline before hashing.
7. Independently derive inventory roots from `read_day_population`: clip source-proven wire ranges from the proved B0 through capture; union covered opening run IDs with source-event/discovered run IDs in that scope, without status, receipt, creation-in-D or latest-attempt pruning. Require discovery exhaustion, complete attempt mapping and every required raw job page for each root, retaining skipped and unstarted jobs. Follow actual nested next tokens and counts. Read all raw rows before day filtering. A missing B0/bootstrap, capped/unclosed traversal, unresolved deletion or required ambiguous identity makes traversal incomplete. `source_reads` binds the actual scope, request identity, time, result and retained response for each paid raw page.
8. Normalize completed inventory jobs and attempts into D from their independently retained source fields and actual execution mapping. Recompute both inventory identity count/digest pairs. Require the index's `traversal_complete`, `unknown_reasons`, `completed_identity_sets`, `ambiguous_attempts` and `deleted_runs` to agree with that derived state, not to override it.
9. Compute `r7_complete` true exactly when all receipt/lane/stream/source predicates pass, inventory traversal is closed, no unresolved deletion or attempt ambiguity remains, both completed identity sets match bidirectionally, and every grouping/sum input has its source proof. Otherwise it is false. Journal completion and cost qualification never clear or veto this independent data result.

### Concrete mixed result and controls

Case 33 proves repository history from B0 `2026-12-01T00:00:00Z` through capture `2026-12-04T00:00:00Z`. Its population has older opening run 100 and in-day source-event run 110, so required frontier roots are exactly those two runs. Raw acquisition retains both attempts and three jobs: one job completed before D and two unstarted jobs. No job or attempt completes in D. The receipt proof independently covers `[2026-12-01T12:00:00Z,capture)`, has one listed and acknowledged queued workflow_run GUID, retained stream sequence 100 and effective publisher/protection proofs. Thus both complete D identity sets are empty with digest `sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`, while the raw population is not empty.

Runs 150, 200 and 300 belong to the later journal fence, not this R7 capture population. The same B0 proof is retained in the journal; it is not labelled unknown. What remains unproved is the source-closed reader-workflow snapshot through first-verifier fence `2026-12-04T01:00:00Z`. Two served source failures leave that range terminal-unresolved, and all predecessor log targets have two failures. Case 33 therefore has `r7_complete:true`, `journal_complete:false`, `r5_credit:false`, a retained non-null data result and the two journal reasons.

Case 71 removes the first twelve required receipt-coverage hours while retaining the same GUID, acknowledged message and equal empty identity sets. Its raw inventory stays closed, but `r7_complete` is false. Its journal is terminal UNKNOWN, so API42 still permits its cursor to advance; the cursor and data verdict need not agree. Case 72 retains a real pending next job page for run 110 and a valid public null data result, but supplies a premature journal-verification claim while data is open. It is an explicit J04 rejection-before-verification control: outcome reject, `demand_invalid` for item-1, no item states, no admitted census/target history, no selected target and no cursor advancement. Its claimed verification failures are not counted. It is not a lawful operational continuation and makes no Combined-day assertion after that refusal. The supplied history and paid requests remain retained; only its claimed verification credit is refused. A separate lawful data-open continuation would stay in the data phase, and two actually failed attempts of a pending unit would follow API42's terminal/cursor rule without a new exception.
