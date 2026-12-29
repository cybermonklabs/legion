# Issue-reference disclosure oracle

Run the complete historical comparison and the naming controls from the repository root:

```sh
artifacts=$(mktemp -d)
DISCLOSURE_ORACLE_OUTPUT_DIR="$artifacts/historical" \
  bazel run --config=ci --jobs=3 \
  //packages/envoy/internal/dispatch/api:references_disclosure_oracle
DISCLOSURE_NAMES_OUTPUT_DIR="$artifacts/names" \
  bazel run --config=ci --jobs=3 \
  //packages/envoy/internal/dispatch/api:references_disclosure_names
```

Each target starts and stops its own PostgreSQL service.
Neither target uses an inherited database URL.
The runners execute prebuilt binaries only: no compiler, Git command or download runs during a proof.
The output directory must be absolute and empty; the runner creates it if absent.
Without an explicit directory, each target keeps its captures below `TEST_UNDECLARED_OUTPUTS_DIR` when set, or below the temporary directory printed by its runner.
Keep the complete `historical` and `names` directories as job artifacts, including failed runs.

These entry points are `bazel run` executables, not ordinary API shards or additional long-running Bazel test rules.
The historical proof has a 7,200-second outer deadline; the naming proof has a 1,200-second outer deadline.
Both include service startup and shutdown, with a forced kill 30 seconds after the deadline.
The underlying historical invocations retain their 20-minute Go timeout, and naming invocations retain their 10-minute timeout.
The ordinary API test keeps its existing build tags and case caps; it does not compile or execute the `referenceoracle` driver.

## Historical comparison

`references_disclosure_head_binary` compiles `api_test`'s source and dependency lists through `go_tagged_inner` with `referenceoracle` and `testhooks`.
`references_disclosure_base` compiles production source fetched at `cd8b69e8f5daf7356720aa54f83f85ff807baef1`, using the same `references_disclosure_oracle_test.go`.
The `references_disclosure_source` action checks the fetched commit identity and records its source archive's SHA-256.
It acquires the historical workspace's Go modules through the repository's checksum-checking module downloader.
Compilation actions use the declared Go SDK and file-only module proxies, with network access blocked.

`references_oracle_compatibility.sh` contains the historical test package's explicit compile-only fixes:

- `issue_list_equality_test.go` scans its frozen listing through the pool instead of the absent `queryListing` helper.
- `references_test.go`, `references_linked_into_test.go`, `v2_references_bound_test.go` and `v2_references_pages_test.go` initialize `referencesBound` through the embedded `graphTestOptions`.
- `agent_interrupts_test.go`, `issue_design_gates_test.go`, `route_callers_world_test.go`, `routes_v2_tour_fixtures_test.go`, `routes_v2_tour_github_account_hooks_test.go`, `routes_v2_tour_role_holders_test.go`, `sight_calls_test.go`, `sight_walk_test.go` and `task_approval_lock_test.go` move unchanged helpers between tagged and untagged test files.
- `issue_close_rename_ingestion_witness_test.go` retains the compatibility input's alignment-only change.

The compatibility action changes no production file or oracle driver.
The build hashes every non-test file under `packages/envoy` before and after applying compatibility and refuses a difference.
The base's `provenance.txt` binds the revision, source archive digest, compatibility-script digest, identical driver digest, unchanged production manifest, SDK version and executable digest in the compile action.
The runtime wiring reads the revision and executable digest from that build output, and `run.sh` checks them before executing either binary.
It also rejects identical base and head executable bytes.
The proof copies `provenance.txt` into its artifact directory as `base-provenance.txt`.

The historical service is `//bazel/postgres:server`, without a current-schema snapshot.
The driver creates and migrates its own named databases.
`DISCLOSURE_ORACLE_SERVER` and `DISPATCH_TEST_DATABASE_URL` name only this service; the old and current package harnesses may build their own templates without requiring the current tree's snapshot digest.

The runner retains each world's manifest, base-derived plan, raw response captures, controls and invocation logs, and drops only its own databases.

The runner seeds `apitest.NewReferencesAccessWorld` and `apitest.NewReferencesAuthorHalfWorld` once each.
Every reader named by their issue backlinks reads sends each form with trees off and on.
The base whole read alone fixes the expected rows and totals, and therefore the page windows:

- v1 whole reads, `counts=only` and both direction pages, with default versions and `versions=latest`;
- v2 `links`, `members` and `linked_from` pages, including each page's total;
- limits 1, 2, 50 and 200 at offsets 0, 1, total−1 when nonnegative, total and total+5.

Page rows are checked against slices of the base whole read.
Incoming v1 rows exclude outgoing nodes; outgoing rows retain their `also_references` value.
For v2, the whole-read comparison covers node, name, kinds and via; the exact base/head capture also covers name trees and the relation's artifact payload.
Every successful page, including an empty page, must report its base whole-read total.
V2 has no separate counts-only query; its counts are the `total` fields checked on every page.

The access fixture adds a supertag link, a result link, a retired document linked both ways beside its issue, a removed comment block, a deleted document's block, a gone person, a stale lens, and a session document with no project.
Both worlds supply author-reserved constraints.
Seeding checks the supplemental links and the removed, deleted, retired, live-result and projectless-session states in the database.

Raw status, body bytes and ETag are compared between base and head, with no ID or timestamp normalization.
The base is captured again without intervening writes; a difference invalidates the comparison.
An additional citation must change a base response without changing its status.
No current-tree whole-read comparison by itself proves historical equality.

After the exact captures, the runner breaks one linked comment's actor in each direction, one at a time.
V1 answers must equal the old build under the same break, including its loader failures.
V2 pages holding the broken comment must answer 500, and all other pages must retain their pre-break status, body and ETag.
The controls require both an old-build v1 failure and a v2 page holding the broken row.
Each restored head capture must equal the original base capture again.

## Naming work

`TestAPlainReferencePageNamesOnlyItsWindow` runs in the ordinary API tests.
It reads a real closure and calls the real plain-page builder, then checks the names written back to the outgoing list and the names returned by either direction's page.
It catches whole-list naming that modifies the read's candidate slices.
It cannot observe names computed on a discarded local clone.

`TestDisclosureHTTPNamesOnlyAnsweredRows` provides that observation with `name-probe.patch` in a disposable source tree.
The patch observes calls to the real `resolvedNode.name`; it is never applied to shipped sources.
The build action copies `references_name_probe_test.go` into the temporary API source directory and applies `name-probe.patch` there.
The source tree is the ordinary API test's declared Go source closure and workspace module files, including `references_summary_names_test.go`.
The test sends actual HTTP plain pages, class pages, newest-order pages, counts and v2 relation pages, with trees off and on.
Each page must name its answered rows once and no other row; counts name none.

The `references_names_green`, `references_names_plain`, `references_names_class` and `references_names_counts` build actions each compile a disposable source copy.
Each mutation build applies the probe and exactly its named mutation:

| Patch | Exact mutation | Expected named failure |
| --- | --- | --- |
| `name-all-plain-candidates.patch` | Name both complete candidate lists before selecting a plain page | `TestAPlainReferencePageNamesOnlyItsWindow` and `TestDisclosureHTTPNamesOnlyAnsweredRows` |
| `name-all-class-candidates.patch` | Replace `read.Name(window)` with `read.Name(links)` in `referenceClassPage` | `TestDisclosureHTTPNamesOnlyAnsweredRows` |
| `name-count-candidates.patch` | Name both candidate lists in the counts branch | `TestDisclosureHTTPNamesOnlyAnsweredRows` |

All four builds compile with `testhooks`.
No probe or mutation changes a shipped source file.
The `references_disclosure_names` target declares those four outputs and `run-names.sh` as runfiles, starts `//bazel/postgres:server_dispatch`, and passes its isolated database URL to each executable.
The runner requires the three green test names to pass without skips.
Each mutant must fail the HTTP naming test for a naming-work assertion, not merely exit nonzero.
Its artifact directory keeps `green.log`, `PLAIN.log`, `CLASS.log`, `COUNTS.log` and each executable's `*-provenance.txt`.

## Build and inventory commands

Build both routes without running either proof:

```sh
bazel build --config=ci --jobs=3 \
  //packages/envoy/internal/dispatch/api:references_disclosure_oracle \
  //packages/envoy/internal/dispatch/api:references_disclosure_names
```

After changing Go sources, regenerate the bounded packages and inspect the test inventory:

```sh
bazel run --config=ci //:gazelle -- \
  packages/envoy/internal/dispatch/api packages/envoy/internal/dispatch/refs
bash bazel/test-inventory.sh
bazel build --config=ci --nobuild \
  //packages/envoy/internal/dispatch/api:references_disclosure_oracle \
  //packages/envoy/internal/dispatch/api:references_disclosure_names
```

A build or analysis result is not a historical-equality result.
The two `bazel run` commands must finish successfully and their output directories must be preserved for that evidence.
