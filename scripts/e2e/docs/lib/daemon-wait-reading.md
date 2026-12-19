# lib/daemon-wait-reading.ts

Read correlated daemon waits and daemon boot, launch, registration, charge and contact records.
This command reads evidence; it neither estimates an effect nor predicts a success rate.
A successful turn-report delivery does not mean the worker's phase succeeded.

## Command

```sh
bun scripts/e2e/lib/daemon-wait-reading.ts \
  --log-project <logging-project> --namespace <namespace> \
  --deployment <daemon-deployment> \
  --from <observation-start-RFC3339> --to <observation-end-RFC3339> \
  --baseline-from <baseline-start-RFC3339> --baseline-to <baseline-end-RFC3339> \
  --evidence <new-evidence-directory>
```

Windows include their start and exclude their end.
The baseline must precede the observation.
Omitting both baseline flags permits a partial reading but leaves the production-week result `UNKNOWN`.
Supplying only one baseline flag is a usage error.
Unknown flags, repeated flags, invalid times and two offline sources are refused before reading logs or obtaining credentials.
`--help` prints the command and exits zero without reading evidence.
`--deployment` accepts the Kubernetes Deployment name or the daemon's project key.
For a project key, matching boot records identify the actual pod and its controller label; the reader does not guess a Kubernetes name from the key.

With neither offline flag, the command obtains the default service account's access token directly from the Google metadata server with `Metadata-Flavor: Google`.
It honours `GCE_METADATA_HOST`, as the repository's native metadata readers do.
It neither impersonates another account nor requests a broker credential.
The access token remains in memory and in the request's authorization header, never in arguments, printed output or saved evidence.
The Logging endpoint is fixed at `https://logging.googleapis.com/v2/entries:list`; redirects are refused.

One ascending query reads the requested namespace from the beginning of the baseline, or the observation when no baseline was supplied, through the end of the observation.
Reading the whole namespace avoids restricting issue pods to the daemon Deployment's labels.
The reader selects daemon pods by the supplied deployment's controller label or pod-name prefix, then selects worker records using the projects identified by those daemons' boot records.
It does not derive a worker's claim, session or generation from a historical notice.
A page failure, malformed response, missing continuation or repeated continuation token leaves explicit incomplete evidence.
An empty page with a next token is not the end of the query.

## Captured Logging pages

Add `--logging-pages <page-manifest.json>` to read saved responses without credentials or network access.
The manifest names each page in request order:

```json
{
  "pages": [
    {"file": "page-1.json"},
    {"file": "page-2.json"}
  ]
}
```

Each page file holds its actual `{ "request": { ... }, "response": { ... } }` envelope.
Paths resolve relative to the manifest.
A manifest may instead contain `queries`, each with a `pages` array of this form, to retain separate queries.
A query may supply `request` once at its top level when its files hold bare response objects.
The request contains `resourceNames`, `filter`, `orderBy` and `pageSize`.
Saved continuation requests must also retain the actual `pageToken`.
The reader checks the entire continuation chain, including empty pages, and retains every request and response.

A complete API response sequence is not necessarily a complete reading window.
`source.coverage[].complete` describes pagination only.
`fullNamespace` requires the reader's exact namespace/time filter and project resource name, with no additional insert-ID, payload, pod or other restriction.
A narrower query therefore remains insufficient even if its final page has no next token.
An offline source always leaves `productionWeek` `UNKNOWN`: a captured-source smoke is not a production observation.

## Rig logs

Add `--rig-evidence <directory>` to read a proof's actual logs without credentials or network access.
The reader descends into the directory and reads regular `.log`, `.jsonl` and `.ndjson` files.
It does not follow symlinks or read unrelated JSON credential/configuration files.
It accepts both text and JSON slog handlers and Go logger prefixes before JSON wait records.
Copied records in a proof log and its daemon log are counted once when their identities, times and fields match.

Rig logs establish only the events they contain, not retention or complete coverage of a production namespace.
Their observation can include real waits, failed calls and positive charge counters while `productionWeek` remains `UNKNOWN`.
A negative control is not rejected merely because its observed behavior is negative.
The separate completeness and behavior fields preserve that distinction.

## Output

Stdout is one JSON object with schema `daemon-wait-reading/v1`.
The same object is saved as `reading.json`.
`pages.json` preserves the full Logging request/response envelopes, and `entries.json` preserves the original entries or rig lines and their file/line provenance.
Files are created exclusively, with mode `0600`, under a directory created with mode `0700`.
Use a new evidence directory for every reading.
Raw Logging and rig evidence can contain private deployment data and must stay in the deployment's approved evidence storage, not public fixtures.

The top-level fields are:

- `source`: input kind, requested project/namespace/deployment, captured files, page metadata and query coverage.

- `observation` and `baseline`: their bounds, completeness, observed behavior, unknown reasons, outcome counts, paired waits, boots, positive charge records, historical notice/failure counts and contact evidence.

- `productionWeek`: `OBSERVED` only for a live API reading with complete observation and baseline windows, each at least seven days long and already ended.
  Every missing prerequisite leaves it `UNKNOWN`.
  `OBSERVED` describes coverage, not a behavior pass.

- `unknown`: production-window limitations, including missing baseline, incomplete week and offline source.
  Each window also has its own evidence limitations under `unknown`.

- `duplicates`: discarded identical entry IDs and duplicate normalized records.

- `normalized`: the shared record stream used by all input sources.

A normalized record keeps its `kind`, logical `atMs`, source `stream`, daemon classification, containing `boot` and `ref` back to the original entry or rig file/line.
It retains available claim/session/generation/incarnation identity and the producer's operation, correlation, phase, outcome and elapsed daemon-wait fields.
Its `data` contains allowlisted boot, charge and contact fields rather than arbitrary request bodies or error text.
Contact evidence keeps logical credit/due values separate from `armed` and `armedFor`.
A lease lapse or stopped process alone is not a charged-death record.

Waits join only by `(producer, producerId, waitId)`.
Start and end must agree on claim, session, launch generation and operation, with ordered times and a nonnegative elapsed daemon wait no longer than the wall span.
Missing, conflicting or boundary-crossing records remain `UNKNOWN` rather than being converted to failures or successes.
`counts` records observed matched outcomes only; zeros in an incomplete window are not complete failure counts.
`workerPhaseOutcome` remains `NOT_RECORDED` even when the call's outcome is `success`.

A daemon registration or contact record must establish the matching launch/session identity before absence of a charge is reported as `NONE_OBSERVED`.
Launch and registration records provide identity context for later daemon charge lines that omit those fields.
A replacement launch/session never supplies that context for an earlier wait.
A related positive charge is `CHARGE_OBSERVED`; a charge with insufficient identity is retained conservatively, not hidden.
Charge association is identity/time evidence, not proof that the outage caused a process end.
A later reset to zero cannot erase an earlier positive counter record.
Positive counter records are retained as records; repeated cumulative counters are not summed into a fabricated number of deaths or failed launches.

Every daemon pod observed in each window needs a boot line in that window.
A referenced boot without its own start line also leaves `MISSING_BOOT`.
The daemon's run-opening record assigns calculations emitted before its serving line to the upcoming boot, not the preceding boot.
Old ten-minute notices and expiry lines are counted separately with `identity: "UNAVAILABLE"`; they are never joined by guessed claim identity or presented as paired success records.

Behavior is one of `NO_OUTAGE_OBSERVED`, `OUTAGE_WITHOUT_WAIT_CALLS`, `SUCCESS_WITHOUT_OBSERVED_CHARGE`, `NON_SUCCESS_OBSERVED`, `CHARGES_OBSERVED` or `UNKNOWN`.
`NO_OUTAGE_OBSERVED` requires complete source and boot evidence with no wait, confirmed contact episode or historical outage record.
`OUTAGE_WITHOUT_WAIT_CALLS` reports a confirmed episode but no correlated phase/start/report calls in the complete window.
Observed negative behavior remains visible when another part of the evidence is incomplete.

## Exit status

- `0`: complete live production/baseline windows without an observed non-successful wait or positive charge; also `--help`.

- `1`: complete live production/baseline windows with a non-successful wait or a positive charge record.

- `2`: usage error, evidence-write failure or any `UNKNOWN` production-week result, including every offline smoke and rig parse.
  A valid negative-control bundle can therefore exit `2` while still reporting its observed charges and refusals.

## Narrow checks

```sh
bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline scripts/e2e/lib/daemon-wait-reading.test.ts
```

The fixture provenance is in `scripts/e2e/lib/testdata/daemon-wait-reading/README.md`.
The final live proof must parse its final rig evidence after its driver ends.
The production-week observation is a separate post-deployment reading, not a prerequisite for this command's unit or captured-source smoke checks.
