# The webhook load corpus (`loadtest/cmd/webhook-corpus`)

`webhook-corpus` makes the corpus of GitHub and Slack webhook deliveries that the intake's load
runs replay, and the load harness's webhook replay too: 10,000 deliveries at a mix file's shares
and body sizes, and one 2 MiB and one 25 MiB body, made from the scrubbed recorded payloads alone.
Its second form, the mix builder, makes a mix file from a traffic read of the listener's webhook
series. It is one command with a subcommand, `mix`, rather than two programs.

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
| `-slack` | `internal/intake/receiver/testdata/slack` | Slack's published bodies, `<type>.json`. |
| `-schemas` | `loadtest/cmd/webhook-corpus/schemas` | octokit/webhooks' JSON schemas at that commit that the derived payloads are checked against. |

The same mix file, payloads and seed give the same bytes: two runs into two directories leave
`diff -r` empty. The run prints the manifest's sha256 on its last line. The corpus of the committed
provisional mix at seed 1 is 10,012 files and 212 MB, and takes about 5 s on a 2-CPU pod.

### What a corpus holds

| File | What it is |
| --- | --- |
| `bodies/<n>.json` | Delivery n's body, the bytes the receiver is sent: the payload as compact JSON, its text field padded to the delivery's size. |
| `deliveries.jsonl` | One line per delivery, in the order the seed gives: its number, route, event and action, its body's file and size, `large` for the two large bodies, and the headers it is sent with. |
| `payloads/derived/<event>-<action>.json` | Each derived payload, unpadded (Derived payloads, below). |
| `manifest.json` | The mix file (its name, sha256, whether it is provisional and the reading it names), the seed, the test secret, the octokit commit, the two large bodies, each pair's payload (recorded or derived, with its deliveries) and every other file with its size and sha256. |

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
- The two large bodies, deliveries 10,001 and 10,002, are `push` deliveries of 2,097,152 and
  26,214,400 bytes, the bodies the harness's runs add each minute; they are outside the mix's
  shares.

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

A pair of the mix with no recorded payload, or whose payload the scrub cannot clean, takes a
derived payload, as the architect decided on 2026-12-07: the scrubbed recorded payload of the
nearest action of its event, its `action` changed, each field octokit/webhooks' schema of the
event and action requires added with a test value, a field the schema requires some value of given
it, and a field of the nearer action's that the schema refuses taken out (`derivations` in
`derived.go`). The generator checks each against its schema, under `schemas/api.github.com/` as
octokit lays them out with a note beside each, with `github.com/santhosh-tekuri/jsonschema/v6`,
which `go.mod` already requires; the schemas' `uri-template` format is left unchecked, since the
module's check refuses the `{/var}` form every GitHub URL template uses. The manifest names each
derived payload with the file it came from, the fields added, changed and removed, and its schema.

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

`issues` `status_changed` has no schema at the pinned commit, so it has no derivation, and the
provisional mix leaves it out. `check_run` `requested_action` is in no mix.

## The mix file

A mix file is JSON: `provisional`, `reading` (the reading it was built from), `about` (its own
text), `routes` (each route's `body_bytes`, a Prometheus histogram's buckets: the share of the
route's deliveries whose body is at most `le` bytes, rising to 1, the sizes even between two
bounds) and `pairs` (each route, event and action, `action` empty for an event with none, with its
`share` of all deliveries and an optional `basis`). The shares add up to 1; the generator gives
each pair its share of the 10,000 within one delivery.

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

The read is the Prometheus HTTP API's answer (`GET /api/v1/query`) to this query over the
listener's webhook delivery series and their body-size histogram:

```text
sum by (route, event, action, hook, le) (increase(<the webhook body-size histogram>_bucket[7d]))
```

A pair's share is its `+Inf` bucket over every pair's, summed over the hooks; a route's histogram
is its buckets summed over its pairs, each over the route's `+Inf`, with any deliveries above the
largest finite bound counted at that bound. The mix it writes is not provisional, and its `about`
names the read's file, sha256, evaluation time and counts. It refuses a read whose series of an
event with an action carry no `action` label (every GitHub event but `push`, `create`, `delete`,
`fork`, `gollum`, `ping`, `public` and `status`), naming the label and the series, and a read that
is no successful vector answer. The series carry the `action` label once the listener serves it;
until then a read of them is refused. `TestTheMixBuilderRefusesAReadWithNoActionLabel` holds the
refusal on `testdata/prometheus/no-action-label.json`, a read in the API's form with the labels
the listener's series carry today, and builds from the same read with `action` added.
`TestAMixFileIsBuiltFromAReading` builds a mix from `testdata/prometheus/with-action-label.json`,
a read in the API's form whose series carry `action`, holds the mix to the read and a corpus of it
to the mix. That read is written by hand (its note); a captured read of a listener whose series
carry `action` replaces it once such a listener exists.

### The corpus of production's reading

Once production's listener serves its webhook series with `action`, this one command makes the
corpus again from a 7-day reading, for the harness's check of its replay, with `PROMETHEUS_URL` set
to the base of the HTTP API of the Prometheus that scrapes production's listeners, which this
public file does not name:

```bash
d=$(mktemp -d) && curl -fsS -G "$PROMETHEUS_URL/api/v1/query" --data-urlencode 'query=sum by (route, event, action, hook, le) (increase(<the webhook body-size histogram>_bucket[7d]))' > "$d/read.json" && go run ./loadtest/cmd/webhook-corpus mix -read "$d/read.json" -reading "production's listeners, 7 days to $(date -u +%FT%TZ)" -out "$d/mix.json" && go run ./loadtest/cmd/webhook-corpus -mix "$d/mix.json" -seed 1 -out "$d/corpus"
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

The staged corpus holds only the committed scrubbed payloads, Slack's published bodies and
padding, so it holds no secret and no private text.

## Tests

`cd packages/envoy && go test ./loadtest/cmd/webhook-corpus`: each test makes its corpus in a
temporary directory (the shared corpus of the provisional mix at seed 1 once, and one more each
for the byte-for-byte comparison, a mix that is not provisional and the mix built from a read),
about 850 MB at most.
`TestTheSameMixAndSeedGiveTheSameCorpus`, `TestTheCorpusFollowsItsMixFile` (each share within 1
point, p50 and p99 within 5%), `TestAMixFileIsBuiltFromAReading`,
`TestTheMixBuilderRefusesAReadWithNoActionLabel`, `TestTheGeneratorRefusesARealHost`,
`TestTheGeneratorRefusesATokenShapedString`, `TestTheGeneratorRefusesAnUnscrubbedLogin`,
`TestADerivedPayloadThatFailsItsSchemaIsRefused`, `TestTheManifestNamesEachDerivedPayload`,
`TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret`, `TestTheCorpusHoldsItsLargeBodies`,
`TestAProvisionalMixIsNamedSoInTheManifest`, and `TestTheModulesURITemplateCheckRefusesGitHubsURLTemplates`,
which holds the module's own `uri-template` check to the refusal that leaves that format unchecked.
