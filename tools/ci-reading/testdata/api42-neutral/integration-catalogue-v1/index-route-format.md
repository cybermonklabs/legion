# API42 index route and two-view cases, candidate v2

## Scope and authority

These 26 cases supply derived synthetic inputs and manually derived answers for `population_binding` and `field_schema`.
They supply no capture, product execution, source-completeness result, measured price, service result or runtime authority.
`population_binding` compares the selected route, member manifest, byte bindings, public boundary and two-view reference.
It does not execute journal finalization, acquire an inventory, validate actual provenance or derive an R7 verdict.
Every semantic case expects `r5_credit:false`.

The governing sources are the retained `v47/reviewed/con-v42.md`, specification v48 and Verification v47.
Line references below identify the retained contract copy.
The public recorder boundary at retained con-v42:586 is the clause identified as C42:595 in the architect's review.
The journal references identify the J02, J04, J19, J20 and NC16 clauses of `journal-proof-format.md`.
No case changes a public report/index member set, endpoint, operation or trust boundary.
Negative cases deliberately violate one selected rule.

## Files and readers

| File | Use |
| --- | --- |
| `index-format-cases.json` | Case descriptors, exact byte digests, the complete slice file manifest and fixture-only EvidenceRef resolution |
| `observations/index.json` | Closed value schemas, units and computations for the seven `index_` observations |
| `cases/index-format/<NN>-<mode>-<predicate>/case.json` | Canonical case wrapper and complete expected object |
| `members/<run>-<attempt>/<artifact>/...` | Exact public member bytes, addressed through the existing run/attempt/member form |
| `source-mapping.json` | Private local mapping from those payload locators to fixture files and artifact names |
| `controlled-inputs/view-pair.json` | Existing `operation-input.schema.json#/$defs/ViewPair`, not a new public member |
| `controlled-inputs/inventory-artifact.json` | Private canonical manifest standing for one immutable artifact in the local resolver |
| `controlled-inputs/original-job-log.jsonl` | External producer source, never a member of a public acquisition artifact |
| `controlled-inputs/execution-premise.json` | Seeded-only exact public execution projection used to compute its execution digest |

The source mapping uses the journal fixtures' existing local mapping convention.
Its booleans and labels grant no authority.
Derive the route from the selected report and compare the actual mapped artifact/member.
The selected document IDs are `selected-report`, `inventory-index`, `view-pair` and `verification-part`.
Other report documents retain historical bytes and do not replace the selected report.

Semantic cases list `producer`, `pod` and `replay`, in that order.
All three compare the supplied route, hashes, shape boundary and canonical references offline.
They do not obtain actual provenance from this fixture.
Only the producer can use the separate synthetic recorder log for independent log recomputation.
The compared witness observation checks the public derived projection, not log-source truth.
Field-schema cases list `producer`, `pod`, `replay` and `runtime`.
Each reads every schema used by those cases, as `observations/components.json` requires.

There is no `InventoryIndex` definition in `wire-forms.schema.json`.
Accordingly, the `inventory_index` descriptor has `schema_uri:null`.
No field-schema case claims to validate that index.
The semantic index predicate checks only the enumerated top-level fields, `parts`, route and view bindings below.
The `RunReport`, mode marker, census part, verification part and `ViewPair` use their existing exact schema URIs.

## Existing artifact routes

Use `P = inventory/item-1/` in seeded mode and the empty prefix in operational mode.
The production day is 2026-12-01 and its capture fence is 2026-12-03T00:00:00.000000Z.
The root is run 200, attempt 1.
The selected continuation is run 400, attempt 1.

| Mode | Selected report | Selected acquisition index |
| --- | --- | --- |
| Seeded | `reading-run-report:reading-run-report.json` | Same artifact, `inventory/item-1/index.json` |
| Operational | `ci-operational-inventory-report:reading-run-report.json` | `ci-inventory-day-2026-12-01:index.json` |

These are con-v42:588,648 and journal-appendix:46-60 routes.
There is no independent public index locator.
Each valid current index lists exactly four existing current-artifact members:

1. `<P>identities.json`.
2. `<P>proof/census/<claim-digest-hex>/400-1.json`.
3. `<P>proof/source/<raw-job-metadata-sha256-hex>.bin`.
4. `<P>proof/verification/<claim-digest-hex>/400-1.json`.

Their actual order follows unsigned UTF-8 name bytes.
The older data page retains run 200's existing artifact locator and exact raw-metadata digest.
The selected index lists current artifact files only.
The retained page remains available through the private mapping and is not charged as another acquisition.
The census and verification parts are built for this slice, not copied from the journal cases.
Their `previous` fields are null.
The current target summary uses `part:null`.
They do not reference their containing index or create a digest cycle.

## Predicate computations

Let `J(x)` be RFC 8785 bytes, `H(x) = sha256(J(x))` and `B(b) = sha256(b)`.
All digests use lowercase hex with the `sha256:` prefix.
Every wrapper is exactly `J(wrapper)` without a terminal newline.
Member descriptors hash exact member bytes.
Every EvidenceRef hashes its ordered `files` array with `H(files)`.
The resolver uses only `dispatch://ACME-9/artifact/fixture-*` version `"1"` entries in this slice manifest.
Production must not enable that resolver.

### Route, parts and source manifest

Con-v42:811 fixes these fourteen top-level index fields:
`repository`, `repository_id`, `day`, `capture_at`, `producer_revision`, `source_digest`, `traversal_complete`,
`unknown_reasons`, `completed_identity_sets`, `ambiguous_attempts`, `deleted_runs`, `parts`, `cost` and `request_inventory_view`.
J02 rejects an added report/index member, private EvidenceRef or standalone proof route.

The route predicate derives the artifact/member from the selected report identity, mode and assigned item.
It compares those values with the local mapping.
A standalone artifact fails even when every index byte and digest remains identical.
This does not validate real GitHub provenance.

For each `parts` row, resolve `name` in that same run, attempt and artifact.
Compare the row's digest with `B(exact member bytes)`.
Require each name once, ordered by unsigned UTF-8 bytes.
Compute `source_digest = H(index.parts)`, including the supplied array order.
This is the existing canonical part manifest from con-v42:811 and journal-appendix:60.
It is not a hash of the whole index and it never includes the index itself.
The missing, duplicate, reordered and wrong-part-digest cases recompute `source_digest`.
Only the source-digest case leaves that equality false.

Con-v42:811 makes missing, repeated, conflicting or corrupt parts an incomplete index.
These cases expect `incomplete` and one `source_coverage` reason for `item-1`.
The order case has the same result because the required ordered manifest does not hold.
J02/NC16 public-shape and standalone-route refusals expect `reject` before an item computation, with no invented public reason.
The report-locator case uses `field_schema` because the exact `RunReport` schema rejects its extra field.
Its expected observations and item states are empty.

### Acquisition and two-view bindings

The operational execution digest uses con-v42:640's exact `operational_inventory_day` projection.
The seeded digest hashes its retained six-field execution projection.
The assigned part has the existing `{execution_digest,caps,items}` wire shape.
Each report recomputes `part_digest = H(part)` and retains the same acquisition, root and request history.
The result digest hashes the con-v42:514 scope and ordered `{family,connection,index,digest}` page identities.
The connection digest hashes the con-v42:458 family-isolated connection set.
The locator is excluded from that data result.

Expand the selected entry's `inventory.acquisition` with its `result_digest` to obtain the canonical reference.
Require its non-null result and the selected repository, day, capture and profile.
The stored `request_inventory_view` is exactly `{inventory_ref}` with that reference.
Copy that view into the existing private `ViewPair`.
Resolve its `inventory_artifact_ref` to the current artifact manifest, then resolve each manifest row through the local member mapping.
Compare `day_verdict_inventory_ref` with `request_inventory_view.inventory_ref` by exact structured equality.
This implements con-v42:600-604,821 and J04.

The valid seeded and operational cases compute equal references.
Each view/verdict negative changes only the private verdict's `root.run_id` from `"200"` to `"201"`.
The request view, original acquisition, index, part digests and EvidenceRef byte bindings remain unchanged.
It therefore computes `incomplete`, `source_coverage item-1`, and `index_views_equal:false`.
This is missing binding credit, not zero request coverage.
Reference equality never starts another traversal or grants request, price, R7 or service credit.

### Public recorder boundary and cost quantities

No public artifact holds a recorder row, a `trace/` member, a job log or a raw archive.
Both `proof/source/` members contain metadata only.
The old page is one terminal raw discovery response with zero rows.
The current raw source contains independent job metadata.
The recorder log remains external under `controlled-inputs/`, with document role `producer_source`.
This implements con-v42:586 and journal-appendix:58,164 (J19).

The log has one open, one request start, one response and one close.
The logical request and response share sequence 1 and therefore describe one physical request.
Normalize all INT64 values as decimal strings and timestamps to six fractional digits.
Hash the three prior logical objects in observation-ID byte order, excluding the close.
The close's observation digest and the independently recomputed digest are equal.
`job_open_digest` and `job_close_digest` hash their complete normalized logical objects.
`log_digest` hashes the exact four-line external log, including its final newline.
The selected-job fallback's `download_digest` hashes those same downloaded log bytes.
Its selected job and held job are the independently metadata-joined run 200/1 job 900.

The `JobWitness` records one expected/observed request, one expected/observed response and last sequence 1.
Its gap, missing-response, conflicting-ID, collection-error and unacknowledged-ID arrays are empty.
Its projection digest omits `evidence`, `reused_from` and `inventory_join.sources`, per journal-appendix:81.
The `LogRead`, target attempt and current summary bind that projection digest through their existing fields.
`JobWitness.evidence.witness_digests` stays empty, which prevents a self-reference.
No field names or hashes contain exported recorder rows.
The parts remain open because census closure and final control-tail proof are outside this selected operation.
No journal completion follows from their represented states or these route checks.

The concrete fixture `cost` object has `raw_requests:1`, `charged_rest_units:1`, `graphql_points:0` and `unknown_requests:0`.
These are the known observed item-call lower bounds from that one REST response.
The continuation adds no item call.
Its separately owned control traffic is not an item request and is not assumed free.
Unproved call completeness, census closure and current/final control-tail evidence still prevent priced or served credit.
These budget names represent con-v42:811's separate quantities in this fixture.
They are not a new normative nested public cost schema.
The retained paragraph does not fix that nested encoding, and this operation does not validate it.

## Typed observations

Every semantic case compares the following observations in name-byte order.
`field_schema` computes none.
Their closed types and operation membership are in `observations/index.json`.

| Observation | Unit | Exact computation and source |
| --- | --- | --- |
| `index_exported_recorder_rows` | Logical recorder rows | Count public JSON objects with recorder `kind` values. Exclude external `producer_source` logs. All cases give 0. Con-v42:586, J19 and appendix:58 |
| `index_manifest` | Part counts, booleans and SHA-256 digest | Compute the seven fields below. Con-v42:811, J02 and appendix:60 |
| `index_public_shape_valid` | Boolean | Compare the fourteen top-level index fields, exact view shape, seven report fields and forbidden private public content. Do not validate unspecified nested cost encoding. Con-v42:588,811, J02/NC16 |
| `index_route_valid` | Boolean | Compare the derived report/mode/item route with the resolved artifact/member. Con-v42:588,648, J02 |
| `index_view_matches_report` | Boolean | Compare the stored reference with the selected acquisition/root/non-null result and assigned scope. Con-v42:600-604, J04 |
| `index_views_equal` | Boolean | Compare the private `ViewPair`, stored request view and resolved artifact binding. Con-v42:604,821 |
| `index_witness` | Request/response counts and boolean | Sum the selected witness counts and compare the existing projection-digest bindings. Do not infer actual log verification. Appendix:81,89, J19/J20 |
| `r5_credit` | Boolean | Always false for derived provenance, using `observations/shared.json` |

`index_manifest` is exactly:

- `part_count`: the length of `index.parts`.
- `missing_parts`: listed rows with no same-artifact byte member.
- `mismatched_parts`: existing listed rows whose digest differs from their exact bytes.
- `duplicate_parts`: the row count minus the number of distinct names.
- `ordered`: whether names are nondecreasing by unsigned UTF-8 bytes, independent of uniqueness.
- `source_digest_matches`: whether the stored source digest equals `H(index.parts)`.
- `recomputed_source_digest`: that computed digest, including supplied order.

The baseline value has counts `4,0,0,0` and both booleans true.
The missing case gives `5,1,0,0`.
The duplicate case gives `5,0,0,1` and keeps nondecreasing order true.
The order case changes only `ordered` to false.
The wrong-part case gives `4,0,1,0`.
The source-digest case changes only `source_digest_matches` to false.
Each `recomputed_source_digest` is the SHA-256 of the concrete supplied canonical array.

`index_witness` is exactly `{requests:1,responses:1,projection_matches:true}` in every semantic case.
It reports the one supplied witness, not an assertion that the complete job/call population is proven.

## Case and review mapping

Each row exists once for `seeded` and once for `operational`.
Replace `<mode>` with that exact mode in the case ID.
Each negative starts from its same-mode valid case.
Only its named predicate changes, with dependent descriptor and EvidenceRef digests recomputed.
There were no index cases to repair or remove.

| Case suffix, after `c42-index-<mode>-` | Operation and result | Finding or control |
| --- | --- | --- |
| `valid` | `population_binding`, accept | B5's exact route, four existing unique ordered parts, recomputed source digest and request view. Also the valid two-view `ViewPair` |
| `missing-part` | `population_binding`, incomplete | B5 nonexistent part, J02 |
| `duplicate-part` | `population_binding`, incomplete | B5 uniqueness, J02 |
| `part-order` | `population_binding`, incomplete | B5 required ordering, appendix:60 |
| `source-digest` | `population_binding`, incomplete | B5 recomputed source manifest |
| `part-digest` | `population_binding`, incomplete | B5 exact part-byte digest, J02 |
| `standalone-proof` | `population_binding`, reject | J02 rejection and NC16 standalone artifact |
| `public-evidence-ref` | `population_binding`, reject | J02 and NC16 private EvidenceRef in public index |
| `index-locator` | `population_binding`, reject | J02 and NC16 added public index locator |
| `report-locator` | `field_schema`, reject | J02 and NC16 added public report locator |
| `view-verdict-mismatch` | `population_binding`, incomplete | B3/B5 two-view mismatch, con-v42:604,821 |
| `viewpair-field-schema` | `field_schema`, accept | Existing ViewPair, wire report/marker and inner-part structural representations |
| `viewpair-missing-locator` | `field_schema`, reject | Existing ViewPair requires its separate private inventory artifact locator |

B5's public-recorder finding is answered by every new fixture's zero exported rows and separate producer-source log.
Existing journal files are outside this slice and are repaired by their owner.
These cases use their own newly built parts and require no copy of a journal trace member.
The typed registry answers B1 for all new `index_` outputs.
No semantic assertion remains under `field_schema`.
All 26 expected objects are derived from the stated predicates, not from the structural validator.

## Structural validation boundary

Run only:

```sh
# From the extracted bundle root:
uv run --with jsonschema==4.25.1 --with rfc8785==0.1.4 python validate-integration-catalogue-v2.py integration-catalogue-v1 index-format-cases.json
```

A pass checks wrapper bytes, member digests, schemas, the component table and registered observation shapes.
It does not execute these semantic predicates or establish their expected answers.
