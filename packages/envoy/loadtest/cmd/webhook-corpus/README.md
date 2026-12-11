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
| `-slack` | `scripts/fixtures/slack` | Slack's published bodies, one for each listener kind that has one (`slackBodies` in `generate.go`): `message` is `event_callback.json`. |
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

The seven-day size reading used by the provisional mix measured a maximum one-hour total of 59,469,265 bytes in GitHub bodies larger than 512 KiB.
The volume is `floor(59,469,265 * 10 * 61 / 60) = 604,604,194` body bytes.
It uses 288 bodies of 2 MiB and one remainder of 624,418 bytes, each above 512 KiB.
These bounded sizes are chunk-packing choices, not a measured traffic distribution.
The consumer must pack the volume bodies into 128 KiB chunks: 4,612 full chunks and one final partial chunk of 100,130 bytes.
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

Each fixed derivation uses the nearest recorded action of its event.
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
  A delivery with no action, counted by the listener as `none`, has an empty action.
  Retained shares add up to 1, and each pair receives its share of 10,000 within one delivery.
- `excluded_pairs` names each pair the mix builder excludes, its reason and its share of the **original read**, before normalization.
  The mix builder excludes GitHub pairs counted as `other`, GitHub pairs without an upstream schema, and Slack kinds without a published body.
  A GitHub pair with an upstream schema stays in the mix even without a committed source payload or fixed derivation.
  Generation refuses it until a valid source or derivation is provided.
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

The metric names and event/action classification below come from the separately pushed listener implementation at [`da67df11d1d53b299ca696c978749a0efdb5b539`](https://github.com/cybermonklabs/legion/tree/da67df11d1d53b299ca696c978749a0efdb5b539/packages/envoy/internal/webhook).
They do not describe a listener built from this checkout.
Production must carry that implementation before the production query below is used.

The read is one Prometheus HTTP API answer (`GET /api/v1/query`), of result type `vector`, to this query over the listener's webhook series:

```promql
sum by (route, event, action, hook) (increase(envoy_webhook_deliveries_total[<span>]))
or
sum by (route, le) (increase(envoy_webhook_body_bytes_bucket[<span>]))
```

The listener counts each verified delivery in `envoy_webhook_deliveries_total` and observes its body in `envoy_webhook_body_bytes` in the same call.
The counter's labels are route, event, hook, action and result; the query sums over result.
The histogram's only label is route, so its buckets carry route and le alone.
Its finite bounds are 1024, 4096, 16384, 65536, 262144, 1048576, 4194304 and 16777216 bytes, then `+Inf`.
Prometheus 3 writes them as `1024.0` or `1.048576e+06`; the builder reads any number Go's `strconv.ParseFloat` reads.

A sample with an `le` label is a route's bucket and must carry route and le alone.
Any other sample is a delivery count and must carry route, event, action and hook.
Counts may be fractions, as `increase()` gives them.
The listener serves a zero-valued cell for each action of an event that has had a delivery; the builder checks such a cell's labels and makes no pair of it.

The builder maps each delivery count to a generator pair:

- GitHub's action `none`, a delivery with no action, becomes an empty action.
- Hooks are summed: a pair's count is its count over all hooks.
  GitHub's hook is the `X-GitHub-Hook-ID` header; Slack's is `none`.
- GitHub's action `other` is excluded: the listener counted an action outside its action list as `other`, so the read does not say which action it was.
- A GitHub pair with no schema at the pinned octokit commit is excluded.
- Slack's event is the listener's kind: `mention` for a body whose inner `event.type` is `app_mention`, otherwise `message`.
  Its action is `none`, so its pair is `slack/<kind>` with an empty action.
  Only `message` has a published body (`scripts/fixtures/slack/event_callback.json`), so a `mention` count is excluded.

Each excluded pair's share is its count over the original total, and its reason says which rule excluded it.
Each retained pair's share is its count over the retained total.
Each route's histogram is its buckets over its `+Inf` count, and holds **all** of the route's deliveries, excluded pairs' included: the buckets carry no event or action, so the builder cannot take an excluded pair's sizes out.
Deliveries above the largest finite bound are counted at that bound.
The mix is not provisional, and its `about` records the source file, sha256, evaluation time, original counts and that its histograms include excluded deliveries.

`schemas/upstream.txt` represents all 291 schema paths in the complete, non-truncated pinned octokit tree.
Its adjacent source note records the source URL, tree hash, inventory hash and extraction command.
The command embeds this compact inventory, so the builder needs no network access.
The locally vendored schemas cover derivations only.
An unvendored schema, such as `workflow_job/completed.schema.json`, is not reported as absent upstream.
This inventory does not synthesize payloads: generation still refuses a retained pair without a recorded body or one of the eight derivations.

The builder writes no mix and refuses an unsuccessful or non-vector answer, a delivery count without route, event, action or hook, a bucket with any label besides route and le, a value that is no count, and a bound that is no size.
It also refuses a route that has deliveries but no finite bucket or no `+Inf` count, buckets that fall or exceed `+Inf`, and a read with no retained delivery.
`TestTheMixBuilderRefusesAReadWithNoActionLabel` holds the refusal of a missing action label on `testdata/prometheus/no-action-label.json`, a hand-written answer of a listener before the action label.
`TestAMixFileIsBuiltFromAReading` builds from `testdata/prometheus/with-action-label.json`, an answer captured from a fresh session listener that replayed the provisional corpus; its source note names the query, versions and the raw answer's sha256.
A fresh listener's counters start at 0, so that capture used the cumulative form of the query, which gives the replay's exact counts:

```promql
sum by (route, event, action, hook) (envoy_webhook_deliveries_total)
or
sum by (route, le) (envoy_webhook_body_bytes_bucket)
```

The production reading remains to be taken, and the production corpus must be regenerated from it, not from these test inputs.

### The corpus of production's reading

This command builds a corpus from a 7-day production reading.
Set `PROMETHEUS_URL` to the API base URL, which does not belong in this public file; the metric names are the listener's public code.

```bash
d=$(mktemp -d) && query='sum by (route, event, action, hook) (increase(envoy_webhook_deliveries_total[7d])) or sum by (route, le) (increase(envoy_webhook_body_bytes_bucket[7d]))' && curl -fsS -G "${PROMETHEUS_URL:?set the production Prometheus API base URL}/api/v1/query" --data-urlencode "query=$query" > "$d/read.json" && go run ./loadtest/cmd/webhook-corpus mix -read "$d/read.json" -reading "production's listeners; query=$query; 7 days to $(date -u +%FT%TZ)" -out "$d/mix.json" && go run ./loadtest/cmd/webhook-corpus -mix "$d/mix.json" -seed 1 -out "$d/corpus"
```

## Staging and reading a corpus

Each corpus version a run uses is staged under the build bucket's `in/`, `<version>` naming the
mix file and the seed (`provisional-2026-12-07-seed-1`).
Generate into `<parent>/corpus`: the recursive copy retains the `corpus` directory name under `<version>/`.

```bash
gcloud storage cp -r <parent>/corpus gs://<build-io bucket>/in/envoy-intake-corpus/<version>/
gcloud storage objects describe gs://<build-io bucket>/in/envoy-intake-corpus/<version>/corpus/manifest.json --format='value(generation)'
```

| Version | Manifest sha256 | Generation of `manifest.json` |
| --- | --- | --- |
| `provisional-2026-12-07-seed-1` | `edf45d593ec22dc828cbb27ecf2d50610af2f81b64fc2484e9857e206eabc0e6` | not staged yet |

A build Job reads it with its build account, which reads `in/`.
It checks every file before replay because any build account may replace an object under `in/`.
It copies `<version>/corpus`, checks `corpus/manifest.json` against the sha256 in the table above, and then checks each file against the manifest.

```bash
mkdir -p download
gcloud storage cp -r gs://<build-io bucket>/in/envoy-intake-corpus/<version>/corpus download/
echo "<the row's manifest sha256>  download/corpus/manifest.json" | sha256sum -c --quiet -
(cd download/corpus && jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c --quiet -)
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
| `TestAMixFileIsBuiltFromAReading` | Build from the captured action-labelled API answer, with expectations computed from the read itself, and generate its corpus. |
| `TestTheMixBuilderRefusesAReadWithNoActionLabel` | Refuse missing action labels without writing a mix, and build the same read with action labels added. |
| `TestTheMixBuilderExcludesPairsWithoutUsablePayloads` | Original-read shares of other-action, schema-less and Slack-kind exclusions, retained normalization, histograms with every delivery, and refusal of a bucket that carries event. |
| `TestTheMixBuilderRefusesInvalidReadings` | Refusal of bad answers, labels, values and buckets; fractional counts and zero-valued cells. |
| `TestTheSameFractionalReadingGivesTheSameMix` | Exact encoded mix bytes across repeated builds with fractional counts at disparate magnitudes. |
| `TestTheSlackPayloadUsesTheListenersKind` | The `message` kind's published body, and refusal of a kind with no body, another outer type, an inner `app_mention` and a Slack action. |
| `TestThePinnedInventoryDistinguishesMissingAndUnvendoredSchemas` | Complete pinned inventory identity and distinct missing/unvendored schema errors. |
| `TestTheGeneratorRefusesARealHost` | Refuse unsanitized hosts. |
| `TestTheGeneratorRefusesATokenShapedString` | Refuse credentials without printing them. |
| `TestTheGeneratorRefusesAnUnscrubbedLogin` | Refuse unsanitized logins. |
| `TestADerivedPayloadThatFailsItsSchemaIsRefused` | Validate derivations and reject missing required fields or absent upstream schemas. |
| `TestTheManifestNamesEachDerivedPayload` | Source hashes, exact transformations and schema validation for all eight derivations. |
| `TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret` | Every file's hash, every signature and the 10,000 + 291 manifest/index invariant. |
| `TestTheCorpusHoldsItsLargeBodies` | Actual signed JSON files, source shape, minute templates and the `CI-lane phase` subtest's exact bytes and chunks. |
| `TestAProvisionalMixIsNamedSoInTheManifest` | Provisional identity, captured check-list ratio and explicit omitted share. |

The generator's local tests and the session-listener capture do not replace the production reading or the staged read-back proof.
