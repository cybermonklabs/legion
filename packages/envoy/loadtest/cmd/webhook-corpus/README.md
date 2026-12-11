# The webhook load corpus (`loadtest/cmd/webhook-corpus`)

`webhook-corpus` makes signed GitHub and Slack deliveries for webhook replay tests.
It writes 10,000 deliveries at a mix file's shares and body sizes, plus 291 supplemental `check_run` bodies.
The supplemental bodies include two minute templates and the failing-CI-lane phase's 604,604,194 bytes.
Inputs are scrubbed recorded GitHub examples, Slack's published bodies and eight schema-checked derivations.
The `mix` subcommand builds a mix file from a Prometheus traffic read.

Run both from `packages/envoy`, where their defaults point. Each exits 0 when it wrote what it
says, 1 on a refusal or a failure, having written no manifest or mix file, and 2 on a usage error.

## Make a corpus

```bash
go run ./loadtest/cmd/webhook-corpus -mix loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json -seed 1 -out "$(mktemp -d)/corpus"
```

| Flag | Default | What it sets |
| --- | --- | --- |
| `-mix` | required | The mix file. |
| `-seed` | required | The seed of the deliveries' order, their delivery ids and the padding's words. |
| `-out` | required | The corpus's directory, new or empty. |
| `-payloads` | `scripts/fixtures/github/recorded` | The scrubbed recorded GitHub payloads, `<event>-<action>.json` (`push.json` for an event with no action), each from octokit/webhooks' payload examples at `aa80c24a3f55354465b8b1438d33dd5602956d0d`, scrubbed by `scripts/scrub-github-fixture`. |
| `-slack` | `scripts/fixtures/slack` | Slack's published bodies, `<type>.json`. |
| `-schemas` | `loadtest/cmd/webhook-corpus/schemas` | octokit/webhooks' JSON schemas at that commit that the derived payloads are checked against. |

The same mix file, payloads, schemas and seed give the same bytes: two runs into two directories leave `diff -r` empty.
The run prints the manifest's sha256 on its last line.
The committed provisional mix produces 10,301 files: 10,291 bodies, eight derived payloads, the index and the manifest.

### What a corpus holds

| File | What it is |
| --- | --- |
| `bodies/<n>.json` | Delivery n's body, the bytes the receiver is sent: the payload as compact JSON, its text field padded to the delivery's size. |
| `deliveries.jsonl` | One line per delivery: number, route, event, action, body path, bytes and signed sender headers. Supplemental entries have `large: true`, `phase: "ci-lane"` and, for the two minute templates, `template: true`. |
| `payloads/derived/<event>-<action>.json` | Each derived payload, unpadded (Derived payloads, below). |
| `manifest.json` | The mix's identity, seed, test secret, octokit commit, 10,000 mixed deliveries, all 291 `large_bodies`, `ci_lane_phase` metadata, each mixed pair's payload and every other file's size and sha256. |

- A GitHub delivery carries the headers GitHub sends: `X-GitHub-Event`, `X-GitHub-Delivery` (a
  UUID of the seed's draws), `X-GitHub-Hook-ID`, `X-GitHub-Hook-Installation-Target-Type` and
  `-ID` (one App's webhook, in test values: `1000001`, `integration`, `1000002`), `User-Agent`
  (`GitHub-Hookshot/webhook-corpus`), `Content-Type` and `X-Hub-Signature-256`. A Slack delivery
  carries `Content-Type`, `X-Slack-Request-Timestamp` (2026-12-07T00:00:00Z plus its number in
  seconds) and `X-Slack-Signature`. GitHub's SHA-1 `X-Hub-Signature` is left out.
- Each is signed with the manifest's `test_secret` by `internal/verify`'s `GithubSignature` and
  `SlackSignature`, the forms `verify.Github` and `verify.Slack` check. The secret is a test
  value, no secret: a replay that gives each send a new delivery id, and every Slack replay,
  whose signature holds the time, signs again with it.
- Sizes: each route's sizes are its histogram's quantiles at even steps, the smallest given to the
  delivery of the smallest payload. A delivery is padded to its size where its payload is smaller,
  and keeps its payload's size where the payload is larger; so a route's p50 and p99 are the
  histogram's, and where the histogram asks for less than a payload's own size, the corpus holds
  the payload's size (in the provisional mix, GitHub's sizes below 12,137 bytes, a completed check
  run's payload, up to about its 34th percentile). The padding is words of lower-case
  letters, appended to one text field of each event (`padFields` in `generate.go`: a check run's
  `output.text`, a pull request's `body`, a comment's `body`, a push's `repository.description`,
  a Slack event's `event_context`, and so on).
- Supplemental bodies stay outside the mixed shares and histograms.
  The manifest's `deliveries` remains 10,000.
  Every supplemental index line has one entry in `large_bodies`, so the index has `deliveries + len(large_bodies)` lines.
  Consumers can ignore the extra phase fields without changing that count.

### Replaying the CI-lane phase

All 291 supplemental bodies are `github` / `check_run` / `completed`, from scrubbed `check_run-completed.json`.
Only `check_run.output.text` is padded.
`ci_lane_phase` records the source filename and sha256, padding field, 61 minutes, 131,072-byte chunks and 604,604,194 volume bytes.
The index and `large_bodies` both identify the phase as `ci-lane`.

| Entries | Role | Replay rule |
| --- | --- | --- |
| 10,001 and 10,002 | `template: true`, respectively 2,097,152 and 26,214,400 bytes | Replay each template once per minute for 61 minutes: 61 pairs, not 122 copied files. |
| 10,003 through 10,291 | Phase volume, `template` absent/false | Replay each entry once over the same 61 minutes, beside the minute templates. |

For ordinary mixed traffic, select `large != true`.
For this phase, select `large == true` and `phase == "ci-lane"`, then separate minute templates from volume entries using `template`.
Apply the replay rules above, rather than replay every supplemental entry once as mixed traffic.
The generator provides the inputs and metadata, not a scheduler or a separate corpus mode.

The volume is `floor(59,469,265 * 10 * 61 / 60) = 604,604,194` body bytes.
It uses 288 bodies of 2 MiB and one remainder of 624,418 bytes, each above 512 KiB.
These bounded sizes are chunk-packing choices, not a measured traffic distribution.
`PutBytes` receives 4,612 full 128 KiB chunks and one final partial chunk of 100,130 bytes.
Only the final volume body's final chunk is partial.
Both minute templates also contain whole chunks.
The 61 template pairs add `61 * (2,097,152 + 26,214,400) = 1,727,004,672` bytes.
The complete phase therefore sends 411 deliveries and 2,331,608,866 bytes, excluding ordinary mixed traffic.

### What it refuses

Before it writes anything it reads every payload the mix needs and refuses, naming the file, the
field (a jq path) and what it found:

- a host other than `example.invalid`: a URL's, an email's or a git address's host, a name ending
  in a public suffix outside them, or an IP address;
- a string shaped as a credential its issuer marks (a GitHub, Slack, Google, AWS, OpenAI,
  Dispatch, Datadog, GitLab or npm token, or a PEM private key), named by its kind and never
  printed;
- a login the scrub did not write: a `login` or `username` value, an email's local part or a
  `@mention` that is not `scrubbed-login-<n>`;
- a pair with no recorded payload and no derivation, a derived payload that fails its schema
  (naming the field and the schema), and a derived pair whose event and action have no schema at
  the pinned commit.

## Derived payloads

A mixed pair without a usable recorded payload takes the nearest recorded action of its event.
The fixed derivation changes `action`, adds required fields with test values, and removes or changes fields that the target schema rejects.
`derivations` in `derived.go` defines the eight transformations below.
The generator validates each result against its vendored schema under `schemas/api.github.com/` with `github.com/santhosh-tekuri/jsonschema/v6`.
Only the `uri-template` format is unchecked: the dependency rejects GitHub's RFC 6570 `{/var}` URL expansions.
All other schema constraints and format checks remain enabled.
The manifest records each derived payload's source, changed fields and schema.

Root `biome.json` excludes `packages/envoy/loadtest/cmd/webhook-corpus/schemas/**` and `packages/envoy/scripts/fixtures/github/recorded/**` from **formatting only**.
The pinned schemas must retain their upstream bytes and provenance hashes.
Recorded GitHub bodies must retain the scrub command's exact output bytes and hashes.
These exclusions do not change file selection, parsing or lint rules.
Authored mix files and hand-written Prometheus test inputs still use the repository formatter.

| Pair | From | Added | Changed | Removed |
| --- | --- | --- | --- | --- |
| `workflow_run` `in_progress` | `workflow_run-requested.json` | | `action` | |
| `pull_request` `edited` | `pull_request-synchronize.json` | `changes` | `action` | `before`, `after` |
| `pull_request` `dequeued` | `pull_request-synchronize.json` | `reason` | `action` | `before`, `after` |
| `pull_request` `enqueued` | `pull_request-synchronize.json` | | `action` | `before`, `after` |
| `merge_group` `destroyed` | `merge_group-checks_requested.json` | `reason` | `action` | |
| `pull_request_review` `edited` | `pull_request_review-submitted.json` | `changes` | `action` | |
| `pull_request_review` `dismissed` | `pull_request_review-submitted.json` | | `action`, `review.state` | |
| `issues` `closed` | `issues-edited.json` | | `action`, `issue.state`, `issue.closed_at` | `changes` |

`issues` `status_changed` has no schema at the pinned commit, so it has no derivation.
The provisional mix names it under `excluded_pairs` (The mix file, below).
`check_run` `requested_action` is in no mix.

## The mix file

A mix file is JSON:

- `provisional`, `reading` and optional `about` describe its source.
- `routes` gives each route's `body_bytes` histogram.
  Each bucket's `share` is the cumulative fraction at most `le` bytes, rising to 1.
  Sizes spread evenly between adjacent bounds.
- `pairs` gives route, event, action and share of retained deliveries, with an optional `basis`.
  An actionless event has an empty action.
  Retained shares add up to 1, and each pair receives its share of 10,000 within one delivery.
- `excluded_pairs` names each GitHub pair without an upstream schema, its reason and its share of the **original read**, before normalization.
  The provisional mix explicitly records `issues` / `status_changed` at `(12892939 / 12896602) * 0.09 * (2 / 2338)`.
  Its existing retained shares and size estimates remain provisional.

`mix/provisional-2026-12-07.json` is provisional, and says so in its `about` and `reading`: it
stands until the listener's webhook series by route, event, action and hook have a reading in
production. It is built from the webhook relay's size readings of 2026-11-30 to 2026-12-07, the
hook inventory's reading of the listener's log lines of 2026-12-07 for the 9% of GitHub's
deliveries that publish, and, for the 91% that do not, the check-run and check-suite lists of the
last 50 commits of `main` in `testdata/ratio/` (each with its note); its `about` says how, and what
is inference. `TestAProvisionalMixIsNamedSoInTheManifest` holds its ratio to that capture.

## The mix builder

```bash
go run ./loadtest/cmd/webhook-corpus mix -read <read.json> -reading '<the query, its source and when>' -out <mix.json>
```

All three flags are required and have no default:

| Flag | What it sets |
| --- | --- |
| `-read` | The Prometheus HTTP API response file. |
| `-reading` | The query's source, span and evaluation time, recorded in the mix. |
| `-out` | The new mix file, which must not exist. |

The read is the Prometheus HTTP API's answer (`GET /api/v1/query`) to this query over the
listener's webhook delivery series and their body-size histogram:

```text
sum by (route, event, action, hook, le) (increase(<the webhook body-size histogram>_bucket[7d]))
```

The builder sums each pair's `+Inf` counts across hooks.
It excludes GitHub pairs absent from the pinned upstream schema inventory, including their histogram bucket counts.
Each retained pair's share uses the retained total.
Each route's histogram uses only retained deliveries on that route.
Deliveries above the largest finite bound are counted at that bound.
The mix is not provisional, and its `about` records the source file, sha256, evaluation time and original counts.

`schemas/upstream.txt` represents all 291 schema paths in the complete, non-truncated pinned octokit tree.
Its adjacent source note records the source URL, tree hash, inventory hash and extraction command.
The command embeds this compact inventory, so the builder needs no network access.
The locally vendored schemas cover derivations only.
An unvendored schema, such as `workflow_job/completed.schema.json`, is not reported as absent upstream.
This inventory does not synthesize payloads: generation still refuses a retained pair without a recorded body or one of the eight derivations.

The builder refuses unsuccessful/non-vector responses and missing action labels on events with actions.
Actionless GitHub events are `push`, `create`, `delete`, `fork`, `gollum`, `ping`, `public` and `status`.
`TestTheMixBuilderRefusesAReadWithNoActionLabel` holds that refusal on `testdata/prometheus/no-action-label.json`.
`TestAMixFileIsBuiltFromAReading` uses `testdata/prometheus/with-action-label.json`.
Both files are hand-written API-shaped test inputs, **not captured listener traffic**.
The required session-listener capture and production reading remain pending the listener's action-labelled series.
The production corpus must be regenerated from that production reading, not relabelled from these test inputs.

### The corpus of production's reading

Once production's listener serves its webhook series with `action`, this command builds a corpus from a 7-day production reading.
Set `PROMETHEUS_URL` to the API base URL and `WEBHOOK_BODY_BYTES_HISTOGRAM` to the histogram's metric basename, without `_bucket`.
These deployment values do not belong in this public file.

```bash
d=$(mktemp -d) && query="sum by (route, event, action, hook, le) (increase(${WEBHOOK_BODY_BYTES_HISTOGRAM:?set the webhook body-size histogram basename}_bucket[7d]))" && curl -fsS -G "${PROMETHEUS_URL:?set the production Prometheus API base URL}/api/v1/query" --data-urlencode "query=$query" > "$d/read.json" && go run ./loadtest/cmd/webhook-corpus mix -read "$d/read.json" -reading "production's listeners; query=$query; 7 days to $(date -u +%FT%TZ)" -out "$d/mix.json" && go run ./loadtest/cmd/webhook-corpus -mix "$d/mix.json" -seed 1 -out "$d/corpus"
```

## Staging and reading a corpus

Each corpus version a run uses is staged under the build bucket's `in/`, `<version>` naming the
mix file and the seed (`provisional-2026-12-07-seed-1`):

```bash
gcloud storage cp -r <dir> gs://<build-io bucket>/in/envoy-intake-corpus/<version>/
gcloud storage objects describe gs://<build-io bucket>/in/envoy-intake-corpus/<version>/manifest.json --format='value(generation)'
```

| Version | Manifest sha256 | Generation of `manifest.json` |
| --- | --- | --- |
| `provisional-2026-12-07-seed-1` | `edf45d593ec22dc828cbb27ecf2d50610af2f81b64fc2484e9857e206eabc0e6` | not staged yet |

A build Job reads it with its build account, which reads `in/`, and checks every file before it
replays, because any build account may replace an object under `in/`: it copies the version,
checks `manifest.json` against the sha256 of its row above, and then each file against the
manifest.

```bash
gcloud storage cp -r gs://<build-io bucket>/in/envoy-intake-corpus/<version> corpus
echo "<the row's manifest sha256>  corpus/manifest.json" | sha256sum -c --quiet -
(cd corpus && jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c --quiet -)
```

The staged corpus contains scrubbed GitHub examples, Slack's published bodies, schema-checked test-value derivations and padding.
It holds no secret or private text.

## Tests

Run one named test at a time from `packages/envoy`:

```bash
GOMAXPROCS=2 go test -count=1 -p=1 -parallel=1 -run '^TestTheCorpusHoldsItsLargeBodies$' ./loadtest/cmd/webhook-corpus
GOMAXPROCS=2 go test -count=1 -p=1 -parallel=1 -run '^TestTheCorpusHoldsItsLargeBodies$/^CI-lane_phase$' ./loadtest/cmd/webhook-corpus
```

Use the same flags with each name below.
The tests generate large corpora in temporary directories and remove them through `TestMain`.
Several tests generate another full corpus, so allow several GB of scratch space.
Whole-package suites run in CI, not an issue pod.

| Test | Behavior |
| --- | --- |
| `TestTheSameMixAndSeedGiveTheSameCorpus` | Exact file inventory and byte-for-byte determinism. |
| `TestTheCorpusFollowsItsMixFile` | Mixed shares within one percentage point, p50 and p99 within 5%, excluding all supplemental bodies. |
| `TestAMixFileIsBuiltFromAReading` | Build from the hand-written action-labelled API response and generate its corpus. |
| `TestTheMixBuilderRefusesAReadWithNoActionLabel` | Refuse missing action labels without writing a mix. |
| `TestTheMixBuilderExcludesPairsWithoutAnUpstreamSchema` | Original-read exclusion share, retained normalization, histograms without dropped buckets and retention of an unvendored upstream pair. |
| `TestThePinnedInventoryDistinguishesMissingAndUnvendoredSchemas` | Complete pinned inventory identity and distinct missing/unvendored schema errors. |
| `TestTheGeneratorRefusesARealHost` | Refuse unsanitized hosts. |
| `TestTheGeneratorRefusesATokenShapedString` | Refuse credentials without printing them. |
| `TestTheGeneratorRefusesAnUnscrubbedLogin` | Refuse unsanitized logins. |
| `TestADerivedPayloadThatFailsItsSchemaIsRefused` | Validate derivations and reject missing required fields or absent upstream schemas. |
| `TestTheManifestNamesEachDerivedPayload` | Source hashes, exact transformations and schema validation for all eight derivations. |
| `TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret` | Every file's hash, every signature and the 10,000 + 291 manifest/index invariant. |
| `TestTheCorpusHoldsItsLargeBodies` | Actual signed JSON files, source shape, minute templates and the `CI-lane phase` subtest's exact bytes and chunks. |
| `TestAProvisionalMixIsNamedSoInTheManifest` | Provisional identity, captured check-list ratio and explicit omitted share. |

The generator's local tests do not replace the pending listener capture or staged read-back proof.
