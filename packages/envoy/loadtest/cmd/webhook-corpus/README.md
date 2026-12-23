# The webhook load corpus (`loadtest/cmd/webhook-corpus`)

`webhook-corpus` makes signed GitHub and Slack deliveries for webhook replay tests.
It writes 10,000 deliveries at a mix file's shares and body sizes, plus 291 supplemental `check_run` bodies.
The supplemental bodies include two minute templates and the failing-CI-lane phase's 604,604,194 bytes.
Inputs are scrubbed recorded GitHub examples, Slack's published callback, eight schema-checked GitHub derivations and a Slack mention derived from that callback.
The `mix` subcommand builds a mix file from a Prometheus traffic read.
The `scan` subcommand runs the scan the generator runs on its inputs (What it refuses, below) on one JSON body; `scripts/scrub-github-fixture` runs it on each body it would write.

Run each from `packages/envoy`, where their defaults point. The generator and `mix` exit 0 when
they wrote what they say, 1 on a refusal or a failure, having written no manifest or mix file,
and 2 on a usage error; `scan` exits as Scan one body, below, says.

## Make a corpus

```bash
go run ./loadtest/cmd/webhook-corpus -mix loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json -seed 1 -out "$(mktemp -d)/corpus"
```

| Flag | Default | What it sets |
| --- | --- | --- |
| `-mix` | required | The mix file. |
| `-seed` | required | The seed of the deliveries' order, their delivery ids and the padding's words. |
| `-out` | required | The corpus's directory, new or empty. |
| `-payloads` | `scripts/fixtures/github/recorded` | The scrubbed recorded GitHub payloads, `<event>-<action>.json` (`<event>.json` for the action `none`, such as `push.json`), each from octokit/webhooks' payload examples at `aa80c24a3f55354465b8b1438d33dd5602956d0d`, scrubbed by `scripts/scrub-github-fixture`. |
| `-slack` | `scripts/fixtures/slack` | Slack's published callback, `event_callback.json`, the source of each Slack kind (`slackBodies` in `slack.go`): `message` uses it as published, and `mention` is derived from it in the corpus (The generated Slack mention, below). |
| `-schemas` | `loadtest/cmd/webhook-corpus/schemas` | octokit/webhooks' JSON schemas at that commit that the derived payloads are checked against. |

The same mix file, payloads, schemas and seed give the same bytes: two runs into two directories leave `diff -r` empty.
The run prints the manifest's sha256 on its last line.
The committed provisional mix produces 10,301 files: 10,291 bodies, eight derived payloads, the index and the manifest.

### What a corpus holds

| File | What it is |
| --- | --- |
| `bodies/<n>.json` | Delivery n's body, the bytes the receiver is sent: the payload as compact JSON, its text field padded to the delivery's size. |
| `deliveries.jsonl` | One line per delivery: number, route, event, action, body path, bytes and signed sender headers. Supplemental entries have `large: true`, `phase: "ci-lane"` and, for the two minute templates, `template: true`. |
| `payloads/derived/<event>-<action>.json`, `payloads/derived/slack-mention.json` | Each derived payload of the mix, unpadded (Derived payloads and The generated Slack mention, below). |
| `manifest.json` | The mix's identity, seed, test secret, octokit commit, 10,000 mixed deliveries, all 291 `large_bodies`, `ci_lane_phase` metadata, each mixed pair's payload and every other file's size and sha256. |

- A GitHub delivery carries the headers GitHub sends: `X-GitHub-Event`, `X-GitHub-Delivery` (a
  UUID of the seed's draws), `X-GitHub-Hook-ID`, `X-GitHub-Hook-Installation-Target-Type` and
  `-ID` (one App's webhook, in test values: `1000001`, `integration`, `1000002`), `User-Agent`
  (`GitHub-Hookshot/webhook-corpus`), `Content-Type` and `X-Hub-Signature-256`. A Slack delivery
  carries `Content-Type`, `X-Slack-Request-Timestamp` (2026-12-07T00:00:00Z plus its number in
  seconds) and `X-Slack-Signature`. GitHub's SHA-1 `X-Hub-Signature` is left out.
- Each is signed with the manifest's `test_secret` by `webhooksig`'s `GithubSignature` and
  `SlackSignature`, the listener's own (`internal/verify`), the forms `webhooksig.Github` and
  `webhooksig.Slack` check. The secret is a test value, no secret: a replay that gives each send a
  new delivery id, and every Slack replay, whose signature holds the time, signs again with it.
- Sizes: each route with at least 100 mixed deliveries samples its histogram at evenly spaced
  quantile midpoints, the smallest given to the delivery of the smallest payload. A route with
  2–99 deliveries keeps those samples except at the nearest-rank p50 and p99 positions, which
  target the histogram's p50 and p99 directly. This includes the provisional mix's three Slack
  deliveries; their sizes must meet the same 5% bound as GitHub's. A route with only one
  delivery keeps median sampling: one body cannot represent two distinct quantiles.
  A delivery is padded to its size where its payload is smaller,
  and keeps its payload's size where the payload is larger; so a route's p50 and p99 are the
  histogram's, and where the histogram asks for less than a payload's own size, the corpus holds
  the payload's size (in the provisional mix, GitHub's sizes below 12,137 bytes, a completed check
  run's payload, up to about its 34th percentile). The padding is words of lower-case
  letters, appended to one text field of each event (`padFields` in `generate.go`: a check run's
  `output.text`, a pull request's `body`, a comment's `body`, a push's `repository.description`,
  `workflow_job.name` for a workflow job, a Slack event's `event_context`, and so on).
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

The relay reading that the provisional mix's `about` text cites counts each request with its headers: 3,172 GitHub requests above 512 KiB in its 7 days, the largest 13,976,537 bytes.
The phase uses an hourly request-byte budget of 59,469,265 bytes, including headers.
Scaling that budget tenfold to 61 minutes gives `floor(59,469,265 * 10 * 61 / 60) = 604,604,194` body bytes.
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

- a host other than `example.invalid`: a URL's, an email's or a git address's host, a bare
  dotted name outside them that is a host by the scan's host rule (below), or an IP address.
  A URL's host is its authority, which the scan reads up to its path, query or
  fragment, whitespace, a quote, an angle bracket, or `[`, `]`, a backtick, `{`, `}`, `|`, `\` or
  `^`, with trailing sentence punctuation left out; the scrub never writes those characters into
  a host. So `https://example.invalid_site.de/x` and `https://example.invalid,github.com/x` are
  refused. After a URL's, an email's or a git address's `example.invalid` and an optional
  `:<port>`, only these may follow: a path, query or fragment (after a git address's host, also
  the `:` that starts its path); whitespace or the end of the text; closing punctuation (`.` `,`
  `:` `;` `)` `]` `>` `` ` `` `*` `'` `"` `!` `?`) and then whitespace or the end; or the `](`
  that opens a markdown link's target. Anything else is refused, so
  ``https://example.invalid`.corp.mycompany.com/x``, `https://example.invalid|corp.example.com/x`
  and `scrubbed-login-1@example.invalid}x` are too;
- a string shaped as a credential its issuer marks (a GitHub, Slack, Google, AWS, OpenAI,
  Dispatch, Datadog, GitLab or npm token, or a PEM private key), named by its kind and never
  printed; no refusal prints a URL's userinfo;
- a URL that carries userinfo, but for the `git@` of an `ssh://git@<host>` URL, named without its
  user or password;
- a login the scrub did not write: a `login` or `username` value, an email's local part or a
  `@mention` that is not `scrubbed-login-<n>`;
- a pair with no recorded payload and no derivation, a derived payload that fails its schema
  (naming the field and the schema), and a derived pair whose event and action have no schema at
  the pinned commit;
- a recorded GitHub payload whose `action` is not the pair's action, or, for the action `none`,
  that has an `action` field at all;
- a Slack body whose outer `type` is not `event_callback`, whose kind under the listener's rule
  is not the pair's event, or whose pair's action is not `none`, and a Slack mention that lacks a
  field Slack's `AppMentionEvent` requires or gives one a type other than its documented one.

### The scan's host rule

A bare dotted name outside a URL's scheme and authority, an email or a git address is a host when
its last label is a top-level domain in the public suffix list's ICANN section
(`golang.org/x/net/publicsuffix`, looked up as `x.<label>`), or `.internal` or `.local`, which
name private networks and which the list does not hold.
The name is read up to the last such label, and found wherever it starts: right after a bare `@`,
as in `<name>@github.com`, or after a `.`, a `\.`, a backtick or a `]` too, its labels joined by
`.`, `\.` or one of the dots below.
So `mycompany.de`, `www.evil.de`, the `evil.de` of `//evil.de/x` and `notes.md` in a text are
refused.

A label may hold letters and digits of any script, with combining marks and hyphens inside it,
and `。` (U+3002), `．` (U+FF0E) and `｡` (U+FF61) part labels as `.` does, as IDNA reads them.
So `bücher.de` is read whole, not as `cher.de`, and a letter, digit or mark of any script, or a
`-`, after a label means the name runs on.
The scan converts the name with `golang.org/x/net/idna` (the `idna.Lookup` profile's `ToASCII`,
each `\.` read as `.`) before the public-suffix lookup, so `evil.рф` is looked up as
`evil.xn--p1ai`.
A host is refused as the text writes it, its own separators kept: `evil.рф`, `пример.рф`,
`evil.中国`, `evil。de`, `evil．de` and `bücher.de` are refused.
A name that cannot be converted is refused whole, such as `ab--cd.zz`, whose label has `--` in
its third and fourth places.
Prose in Chinese or Russian whose last label is no top-level domain, such as `这是测试。这是第二句。`
or `файл.текст`, names no host.

The rule reads a URL's path, query and fragment as it reads any other text: the scan blanks only a
URL's scheme and authority before it, so the `notes.md` of
`https://example.invalid/o/r/blob/main/notes.md` is refused.
The scrub rewrites a host only where it stands as a URL's authority, an email's host or a git
address's host, so this rule is the only guard against a host written inside a path, as in
`https://example.invalid/redirect/evil.de/x`.
A file name that a recorded payload needs, in a URL's path as in any other text, passes only as a
token of the exemption list below, with the payloads that hold it.

A file name whose extension is a country code names no host, so a name that equals a token of
the exemption list, whole, as written and in its letter case, is none.
The list is `hostExemptions` in `scan.go`. It holds four tokens, each with the payloads under
`scripts/fixtures/github/recorded/` that hold it:

- `README.md`: `check_suite-completed.json` (`.check_suite.head_commit.message`),
  `merge_group-checks_requested.json` (`.merge_group.head_commit.message`) and
  `pull_request_review_comment-created.json` (`.comment.path`);
- `host-go.test.sh` and `test-lib.sh` (`.sh` is Saint Helena's code):
  `suite-partial-rerun-136193127280.json` (`.suite.head_commit.message`);
- `github.run`, the GitHub Actions context of `github.run_attempt` in a job's literal `name:`
  expression, which GitHub posts as the check run's name (`.run` is a top-level domain): the
  `.latest` and `.all` check runs' names of `suite-full-rerun-136214116973.json`,
  `suite-failed-rerun-136210303757.json`, `suite-partial-rerun-136193127280.json` and
  `suite-cancelled-skipped-136221886086.json`.

`README.MD`, `docs.md` and `README.md.bak` are still hosts, and a new token takes a reviewed
change to that list.
The scrub runs this scan on each body it would write (Scan one body, below), so one rule refuses
a host in both programs.

## Scan one body

```bash
go run ./loadtest/cmd/webhook-corpus scan <body.json>
```

`webhook-corpus scan [<body.json> | -]` reads one JSON body from the file, or from standard input with no argument or `-`, and takes no flag.
It runs the same scan the generator runs on each payload it reads (What it refuses, above) and prints each finding on standard output, one a line, as `<field>: <what>`: the field is a jq path, as the generator's refusals name it, with no file name in front, as in `.comment.body: a host other than example.invalid (mycompany.de)`.
It exits 0 when it found nothing, having printed nothing, 1 when it found something, and 2 on a usage error, a file it cannot read or a body that is not one JSON value.
`scripts/scrub-github-fixture` runs it on each body it would write and refuses what it finds, so one rule refuses a host in both programs.

## Labels

Every pair key, excluded pair, manifest `payloads` entry and `deliveries.jsonl` line names its event and action with the labels the listener counts the delivery under in `envoy_webhook_deliveries_total`, at the listener implementation linked under The mix builder:

- A GitHub event is the `X-GitHub-Event` header, and its action is the payload's `action` when the listener lists it.
  An event whose payload has no `action`, such as `push`, has the action `none`, never an empty action.
  An action outside the listener's list is `other`: the read does not say which action it was.
- A Slack event is the listener's kind: `mention` for a body whose inner `event.type` is `app_mention`, and `message` for every other body.
  Every Slack delivery has the action `none`.

A mix file must use these labels: `parseMix` refuses, naming the pair, an empty action, a retained Slack event other than `message` or `mention`, and a Slack action other than `none`.
An excluded pair is held to the same labels, except that an excluded Slack event may be a kind the generator has no body for.
`recordedName`, `schemaPath` and `hasUpstreamSchema` read the action `none` as the event's payload and schema with no action: `push.json` and `push/event.schema.json`.

The generator's Slack rule, app_mention to `mention` and every other event to `message` (`slackKind` in `slack.go`), follows the listener classification pinned at [`packages/envoy/internal/contracts/normalize.go` at `da67df11d1d53b299ca696c978749a0efdb5b539`](https://github.com/cybermonklabs/legion/blob/da67df11d1d53b299ca696c978749a0efdb5b539/packages/envoy/internal/contracts/normalize.go).
`packages/envoy/internal/contracts/normalize.go` holds the rule as the unexported `slackKind`; the generator keeps a local copy for its ordered JSON representation.

## Derived payloads

Each fixed derivation uses the nearest recorded action of its event.
The fixed derivation changes `action`, adds required fields with test values, and removes or changes fields that the target schema rejects.
`derivations` in `derived.go` defines the eight transformations below.
The generator validates each result against its vendored schema under `schemas/api.github.com/` with `github.com/santhosh-tekuri/jsonschema/v6`.
Only the `uri-template` format is unchecked: the dependency rejects GitHub's RFC 6570 `{/var}` URL expansions.
All other schema constraints and format checks remain enabled.
The manifest records each derived payload's source, its source's sha256, the fields added, changed and removed, and the schema it passed.

Root `biome.json` excludes `packages/envoy/loadtest/cmd/webhook-corpus/schemas/**`, `packages/envoy/scripts/fixtures/github/recorded/**` and `packages/envoy/scripts/fixtures/slack/event_callback.json` from **formatting only**.
The pinned schemas must retain their upstream bytes and provenance hashes.
Recorded GitHub bodies must retain the scrub command's exact output bytes and hashes.
The published Slack callback must retain Slack's literal bytes and the committed hash in its `SOURCES.md`.
These exclusions do not change file selection, parsing or lint rules.
Authored mix files and Prometheus test inputs still use the repository formatter.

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

## The generated Slack mention

Slack's published callback (`scripts/fixtures/slack/event_callback.json`) has the inner event `reaction_added`, so it is a `message`.
A `slack/mention/none` pair takes a body derived from it only in the generated output, and the committed callback and its source hashes stay as they are.
`loadSlackPayload` in `slack.go` makes the derived body with inline `setField`, `addField` and `removeField` calls:

| Fields | Change |
| --- | --- |
| `event.type` | Changed from `reaction_added` to `app_mention`. |
| `event.channel`, `event.text`, `event.ts` | Added with the test values `C123ABC456`, `A generated test mention` and `1465244570.336841`. |
| `event.item`, `event.item_user`, `event.reaction` | Removed: they belong to `reaction_added`. |
| `event.user`, `event.event_ts` | Kept as published. |

The test text holds no `@`, host or token shape, so it passes the scan above.
The generator then checks the derived body, and refuses it otherwise:

- its outer `type` is `event_callback`;
- each field Slack's [`AppMentionEvent`](https://docs.slack.dev/tools/node-slack-sdk/reference/types/interfaces/AppMentionEvent) requires is present with its documented type: `type`, `channel`, `text`, `ts` and `event_ts` are strings;
- `user`, which `AppMentionEvent` marks optional, is a string when it is present;
- the generator's Slack rule gives it the kind `mention`.

These are checks of Slack's documented fields and types: no octokit/webhooks schema describes a Slack body, and none is applied to it.
The corpus writes the body to `payloads/derived/slack-mention.json`, and its delivery bodies pad its `event_context`, as a `message` delivery's do.
Each delivery's `X-Slack-Signature` is computed over the generated bytes, so `webhooksig.Slack` checks those bytes, and a body changed after signing fails it.

The manifest's `payloads` entry of the mention keeps the field layout of every derived entry, with `derived` filled in:

- `from` is `event_callback.json` and `from_sha256` is that file's sha256;
- `fields_added` is `["event.channel", "event.text", "event.ts"]`, `fields_changed` is `["event.type"]`, and `fields_removed` is `["event.item", "event.item_user", "event.reaction"]`;
- `schema` is the empty string: no JSON schema checked the body. A reader of the manifest checks a derived Slack body against `AppMentionEvent`'s documented fields above, and a derived GitHub body against the octokit schema its `schema` names.

The provisional mix has no `mention` pair, because no production reading gives Slack's kinds.
The session capture's bootstrap mix exercises both Slack kinds, and a mix built from that capture generates both bodies.

## The mix file

A mix file is JSON:

- `provisional`, `reading` and optional `about` describe its source.
- `routes` gives each route's `body_bytes` histogram.
  Each bucket's `share` is the cumulative fraction at most `le` bytes, rising to 1.
  Sizes spread evenly between adjacent bounds.
- `pairs` gives route, event, action and share of retained deliveries, with an optional `basis`.
  The event and action are the listener's labels (Labels, above): `none` for a GitHub event with no action, and `message` or `mention` with `none` on Slack.
  Retained shares add up to 1, and each pair receives its share of 10,000 within one delivery.
- `excluded_pairs` names each pair the mix builder excludes, its reason and its share of the **original read**, before normalization.
  The mix builder excludes GitHub pairs counted as `other`, GitHub pairs without an upstream schema, and Slack kinds the generator has no body for.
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

The builder keeps each delivery count's route, event and action labels as the generator pair's:

- GitHub's action `none`, a delivery with no action, stays `none`.
- Hooks are summed: a pair's count is its count over all hooks.
  GitHub's hook is the `X-GitHub-Hook-ID` header; Slack's is `none`.
- GitHub's action `other` is excluded, with the reason that it is outside the listener's action list: the read does not say which action it was.
- A GitHub pair with no schema at the pinned octokit commit is excluded.
- Slack's event is the listener's kind, `message` or `mention`, and its action is `none`, so its pair is `slack/message/none` or `slack/mention/none`.
  The generator has a body for both kinds (The generated Slack mention, above); a Slack kind it has no body for is excluded.
- A counted delivery whose action is empty, or a Slack one whose action is not `none`, is refused, naming its series.
  The listener's zero-valued cells, Slack's `other` among them, count no delivery and make no pair.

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
`TestTheMixBuilderRefusesAReadWithNoActionLabel` holds the refusal on `testdata/prometheus/session-capture-without-action.json`, a negative-control copy of the captured answer with the action removed from its highest-count positive GitHub counter.
It restores that one label and checks the generated mix's share for the restored pair.
`TestAMixFileIsBuiltFromAReading` builds from `testdata/prometheus/session-capture.json`, an answer captured from a fresh session listener after a bootstrap replay of 9,000 GitHub deliveries, 500 Slack messages and 500 generated Slack mentions.
Its source note names the query, versions, builds Job, listener controls and raw answer's sha256.
A fresh listener's counters start at 0, so that capture used the cumulative form of the query, which gives the replay's exact counts:

```promql
sum by (route, event, action, hook) (envoy_webhook_deliveries_total)
or
sum by (route, le) (envoy_webhook_body_bytes_bucket)
```

The production reading remains to be taken, and the production corpus must be regenerated from it, not from these test inputs.

### Capturing a session read

The committed captured read comes from a fresh session listener built from commit `da67df11d1d53b299ca696c978749a0efdb5b539`, the listener whose webhook series this builder reads.
A builds Job runs the procedure below: the listener, its NATS server and a Prometheus server run in one pod and talk over loopback, so it needs no user namespace and no cluster service.
It needs Go 1.27.3, `git`, `curl` and `python3` on the `PATH`, and a checkout of this repository at the head under test in `$SRC`; `W` names an empty work directory (a new one by default).
It leaves the listener, NATS and Prometheus running, so a check can post to them after the read.
It prints each one's process id as it starts it (`nats_pid=`, `listener_pid=` and `prometheus_pid=`) and keeps it in `NATS_PID`, `LISTENER_PID` and `PROMETHEUS_PID`; end them by those process ids, or with the pod.

The replay is the mixed deliveries of a bootstrap test mix: the provisional mix's GitHub pairs scaled to 90% of the deliveries, Slack `message` at 5% and the generated Slack `mention` at 5%.
It exercises every class the listener counts; it is no production reading, and it changes no share of the committed provisional mix.
The listener starts fresh, so its cumulative counters are the replay's exact totals, and the query reads them without `increase()`.
<!-- capture-procedure:start -->

```bash
set -euo pipefail
LISTENER_SHA=da67df11d1d53b299ca696c978749a0efdb5b539
W=${W:-$(mktemp -d)}
cd "$W"

# Prometheus 3.16.0, checked against the release's sha256sums.txt.
curl -fsSL -o prom.tgz https://github.com/prometheus/prometheus/releases/download/v3.16.0/prometheus-3.16.0.linux-amd64.tar.gz
echo '68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34  prom.tgz' | sha256sum -c -
tar -xzf prom.tgz

# The listener and its NATS server, built from the listener commit. fetch_base_commit fetches it
# one commit deep into a shallow checkout, and with its history into a whole one, which a depth
# would make shallow for every worktree of its clone.
. "$SRC/scripts/e2e/lib/merge-base.sh"
fetch_base_commit "$SRC" "$LISTENER_SHA"
git -C "$SRC" worktree add -q "$W/listener-src" "$LISTENER_SHA"
(cd "$W/listener-src/packages/envoy" && go build -o "$W/listener" ./cmd/listener && go build -o "$W/natsd" ./internal/testnats/cmd/natsd)

# The bootstrap mix and its corpus, from the head under test.
python3 - "$SRC/packages/envoy/loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json" "$W/bootstrap-mix.json" <<'PY'
import hashlib, json, sys
raw = open(sys.argv[1], 'rb').read()
mix = json.loads(raw)
github = sum(p['share'] for p in mix['pairs'] if p['route'] == 'github')
for pair in mix['pairs']:
    pair['share'] = pair['share'] / github * 0.9 if pair['route'] == 'github' else 0.05
mix['pairs'].append({'route': 'slack', 'event': 'mention', 'action': 'none', 'share': 0.05})
mix['reading'] = 'Bootstrap test mix for a session capture: 90% GitHub, 5% Slack message, 5% generated Slack mention; no production reading'
mix['about'] = ['Made from the provisional mix with sha256 ' + hashlib.sha256(raw).hexdigest() + '; the provisional mix itself is unchanged.']
open(sys.argv[2], 'w').write(json.dumps(mix, indent=2) + '\n')
PY
(cd "$SRC/packages/envoy" && go run ./loadtest/cmd/webhook-corpus -mix "$W/bootstrap-mix.json" -seed 1 -out "$W/corpus")
SECRET=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["test_secret"])' "$W/corpus/manifest.json")

# NATS with JetStream on a port of its own, then the listener on 127.0.0.1:9020.
"$W/natsd" -p -1 -store_dir "$W/nats-store" >"$W/nats.log" 2>&1 &
NATS_PID=$!
printf 'nats_pid=%s\n' "$NATS_PID"
for _ in $(seq 120); do grep -q 'Server is ready' "$W/nats.log" && break; sleep 0.5; done
NATS_ADDR=$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$W/nats.log" | head -n1)
PORT=9020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=webhook-corpus-capture NATS_URLS="nats://$NATS_ADDR" \
  ENVOY_WEBHOOKS=github,slack ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" ENVOY_SLACK_SIGNING_SECRET="$SECRET" \
  ENVOY_VERDICT_APP_ID=2 "$W/listener" >"$W/listener.log" 2>&1 &
LISTENER_PID=$!
printf 'listener_pid=%s\n' "$LISTENER_PID"
for _ in $(seq 240); do
  grep -q 'webhooks open' "$W/listener.log" && curl -fsS http://127.0.0.1:9020/healthz | grep -q '"status":"healthy"' && break
  sleep 0.5
done

# Prometheus scraping the listener each second.
cat >"$W/prom.yml" <<'YAML'
global:
  scrape_interval: 1s
  scrape_timeout: 1s
scrape_configs:
  - job_name: envoy-listener
    static_configs:
      - targets: ['127.0.0.1:9020']
YAML
"$W/prometheus-3.16.0.linux-amd64/prometheus" --config.file="$W/prom.yml" --storage.tsdb.path="$W/prom-data" \
  --web.listen-address=127.0.0.1:9090 >"$W/prometheus.log" 2>&1 &
PROMETHEUS_PID=$!
printf 'prometheus_pid=%s\n' "$PROMETHEUS_PID"
for _ in $(seq 120); do curl -fsS http://127.0.0.1:9090/-/ready >/dev/null 2>&1 && break; sleep 0.5; done

# The signed replay: each mixed delivery with the headers its index line holds, and each Slack
# delivery signed again at send time, since a Slack signature holds its timestamp.
{ python3 - "$W/corpus" <<'PY'
import collections, hashlib, hmac, json, pathlib, sys, time, urllib.request
corpus = pathlib.Path(sys.argv[1])
secret = json.loads((corpus / 'manifest.json').read_text())['test_secret'].encode()
answers = collections.Counter()
for line in (corpus / 'deliveries.jsonl').read_text().splitlines():
    d = json.loads(line)
    if d.get('large'):
        continue
    body = (corpus / d['body']).read_bytes()
    headers = dict(d['headers'])
    if d['route'] == 'slack':
        ts = str(int(time.time()))
        headers['X-Slack-Request-Timestamp'] = ts
        headers['X-Slack-Signature'] = 'v0=' + hmac.new(secret, b'v0:' + ts.encode() + b':' + body, hashlib.sha256).hexdigest()
    request = urllib.request.Request('http://127.0.0.1:9020/webhook/' + d['route'], data=body, headers=headers, method='POST')
    with urllib.request.urlopen(request, timeout=120) as answer:
        answers[(d['route'], d['event'], answer.status)] += 1
for key, n in sorted(answers.items()):
    print(*key, n)
print('replayed', sum(answers.values()))
PY
} | tee "$W/replay.txt"

# The scrape-completion check: both the counter and histogram have all 10,000 deliveries.
# Keep this query's precise evaluation time; flooring the wall clock could select an older scrape.
T=
for _ in $(seq 60); do
  state=$(curl -fsS --get http://127.0.0.1:9090/api/v1/query \
    --data-urlencode 'query=sum(envoy_webhook_deliveries_total) + sum(envoy_webhook_body_bytes_count)' |
    python3 -c 'import json, sys; r = json.load(sys.stdin)["data"]["result"]; print(int(float(r[0]["value"][1])), r[0]["value"][0]) if r else print(0, 0)')
  read -r n evaluated <<<"$state"
  if [ "$n" -eq 20000 ]; then T=$evaluated; break; fi
  sleep 1
done
[ -n "$T" ]
printf 'evaluation_time=%s\n' "$T"

# The read at that same fixed evaluation time.
curl -fsS --get http://127.0.0.1:9090/api/v1/query --data-urlencode "time=$T" \
  --data-urlencode 'query=sum by (route, event, action, hook) (envoy_webhook_deliveries_total) or sum by (route, le) (envoy_webhook_body_bytes_bucket)' \
  >"$W/read.json"
sha256sum "$W/read.json"
go version
"$W/prometheus-3.16.0.linux-amd64/prometheus" --version
```

<!-- capture-procedure:end -->

The committed `session-capture.json` is the raw answer formatted by the repository's Biome, which changes whitespace alone.
The negative-control copy, `session-capture-without-action.json`, removes `action` only from the highest-count positive GitHub counter whose action is neither `none` nor `other`.
It preserves every other label, value, sample and timestamp.
After `bun install` at the repository root, run this in the capture's shell:

```bash
cd "$SRC/packages/envoy"
cp "$W/read.json" loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture.json
python3 -c 'import json, sys; a = json.load(open(sys.argv[1])); s = max((s for s in a["data"]["result"] if "le" not in s["metric"] and s["metric"]["route"] == "github" and s["metric"]["action"] not in ("none", "other") and float(s["value"][1]) > 0), key=lambda s: float(s["value"][1])); del s["metric"]["action"]; json.dump(a, open(sys.argv[2], "w"), indent=2)' \
  "$W/read.json" loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture-without-action.json
bunx biome format --write loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture*.json
```

### The corpus of production's reading

This command builds a corpus from a 7-day production reading.
Set `PROMETHEUS_URL` to the API base URL, which does not belong in this public file; the metric names are the listener's public code.

```bash
d=$(mktemp -d) && query='sum by (route, event, action, hook) (increase(envoy_webhook_deliveries_total[7d])) or sum by (route, le) (increase(envoy_webhook_body_bytes_bucket[7d]))' && curl -fsS -G "${PROMETHEUS_URL:?set the production Prometheus API base URL}/api/v1/query" --data-urlencode "query=$query" > "$d/read.json" && go run ./loadtest/cmd/webhook-corpus mix -read "$d/read.json" -reading "production's listeners; query=$query; 7 days to $(date -u +%FT%TZ)" -out "$d/mix.json" && go run ./loadtest/cmd/webhook-corpus -mix "$d/mix.json" -seed 1 -out "$d/corpus"
```

## Staging and reading a corpus

Each corpus version a run uses is staged under the build bucket's `in/`, `<version>` naming the
mix, the seed and the commit whose generator wrote it (`provisional-2026-12-07-seed-1-15edc0b6`).
Generate into `<parent>/corpus`: the recursive copy retains the `corpus` directory name under `<version>/`.
Staging copies with `--if-generation-match=0`, so it never replaces a version another run uses.

```bash
gcloud storage cp -r --if-generation-match=0 <parent>/corpus gs://<build-io bucket>/in/envoy-intake-corpus/<version>/
gcloud storage objects describe gs://<build-io bucket>/in/envoy-intake-corpus/<version>/corpus/manifest.json --format='value(generation)'
```

| Version | Mix | Manifest sha256 | Generation of `manifest.json` |
| --- | --- | --- | --- |
| `provisional-2026-12-07-seed-1-15edc0b6` | `mix/provisional-2026-12-07.json` | `5490fe40accac26b48ea7bf43961667ff87ad40fe6c467c2b6d4c608609d5b99` | `1797005297292808` |
| `session-capture-2026-12-11-seed-1-15edc0b6` | `captured-mix.json`, built from `testdata/prometheus/session-capture.json` as below | `45a8a5ea93a409f90cf4b97189f8227672460f29c0d08206c5ee918828ecbcc5` | `1797005520730509` |

The captured version's mix comes from the committed session capture, with this reading text and file name, which the manifest records:

```bash
go run ./loadtest/cmd/webhook-corpus mix -read loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture.json \
  -reading 'the session capture testdata/prometheus/session-capture.json from builds Job infra8775-capture-precise-dfq6b' \
  -out <parent>/captured-mix.json
go run ./loadtest/cmd/webhook-corpus -mix <parent>/captured-mix.json -seed 1 -out <parent>/corpus
```

A build Job reads it with its build account, which reads `in/`.
It checks every file before replay because any build account may replace an object under `in/`.
It copies `<version>/corpus`, checks `corpus/manifest.json` against the sha256 in the table above, and then checks each file against the manifest.

```bash
mkdir -p download
gcloud storage cp -r gs://<build-io bucket>/in/envoy-intake-corpus/<version>/corpus download/
echo "<the row's manifest sha256>  download/corpus/manifest.json" | sha256sum -c --quiet -
(cd download/corpus && jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c --quiet -)
```

The staged corpus contains scrubbed GitHub examples, Slack's published callback, schema-checked test-value derivations, any Slack mention derived from the callback with test values, and padding.
It holds no secret or private text.

## Tests

Run one named test at a time from `packages/envoy`:

```bash
GOMAXPROCS=2 go test -count=1 -p=1 -parallel=1 -run '^TestTheCorpusHoldsItsLargeBodies$' ./loadtest/cmd/webhook-corpus
GOMAXPROCS=2 go test -count=1 -p=1 -parallel=1 -run '^TestTheCorpusHoldsItsLargeBodies$/^CI-lane_phase$' ./loadtest/cmd/webhook-corpus
```

Use the same flags with each name below.
The tests generate large corpora in temporary directories and remove them through `TestMain` or `t.TempDir`.
Several tests generate another full corpus, so allow several GB of scratch space.
Whole-package suites run in CI, not an issue pod.

| Test | Behavior |
| --- | --- |
| `TestTheSameMixAndSeedGiveTheSameCorpus` | Exact file inventory and byte-for-byte determinism. |
| `TestTheCorpusFollowsItsMixFile` | Mixed shares within one percentage point and nearest-rank p50 and p99 within 5% for GitHub and the provisional mix's three Slack deliveries, excluding supplemental bodies. |
| `TestSparseRoutesKeepTheirHistogramQuantiles` | For every route size from 2 through 99, ordered targets with exact nearest-rank p50/p99 and unchanged other midpoint samples; unchanged dense sampling at 100, 101, 1000 and 10,000 bodies. |
| `TestAMixFileIsBuiltFromAReading` | Build from the captured action-labelled API answer, including both Slack kinds, with expectations computed from the read itself, and generate its corpus once (`sharedReadCorpus`), which `TestTheGeneratedSlackMentionIsDerivedAndSigned` also reads. |
| `TestTheMixBuilderRefusesAReadWithNoActionLabel` | Refuse one missing action label without writing a mix, then restore it and check the built mix's restored pair share and reading. |
| `TestTheMixBuilderExcludesPairsWithoutUsablePayloads` | Original-read shares of other-action, schema-less and unknown Slack-kind exclusions, retained `none`, `message` and `mention` pairs, retained normalization, histograms with every delivery, and refusal of a bucket that carries event. |
| `TestTheMixBuilderRefusesInvalidReadings` | Refusal of bad answers, labels, values and buckets, of a counted empty action and of a Slack action other than `none`; fractional counts and zero-valued cells, Slack's `other` among them. |
| `TestTheSameFractionalReadingGivesTheSameMix` | Exact encoded mix bytes across repeated builds with fractional counts at disparate magnitudes. |
| `TestTheSlackPayloadUsesTheListenersKind` | The `message` kind's published body and the `mention` kind's derived body, each classified by the generator's Slack rule, and refusal of a kind with no body, another outer type, an inner `app_mention` declared as `message`, a Slack action and an empty Slack action. |
| `TestTheGeneratedSlackMentionIsDerivedAndSigned` | In the corpus of the mix built from the captured answer (`sharedReadCorpus`): the derived mention's exact manifest metadata, sha256 and file inventory entry, its documented field types, its `mention` kind, its published `event.user` and `event.event_ts`, its safety scan, and for every mention delivery its Slack signature over the generated bytes, a copy with `event.type` `reaction_added` refused as no mention, a body changed after signing failing `webhooksig.Slack`, and no difference from the derived body but `event_context` padding; and the published callback's unchanged sha256. |
| `TestTheSlackMentionRequiresItsDocumentedFields` | Refusal, naming the field, of a derived mention that lacks a required `AppMentionEvent` string field (`channel`, `text`, `ts` or `event_ts`) or gives one a non-string value, and of a non-string `user`; an absent `user` passes. |
| `TestAMixFileUsesTheListenersLabels` | The committed provisional mix parses. Copies relabelled in its decoded JSON and encoded by `encodeMix` are refused, naming the pair, with no manifest written: `github/push/` (empty action), `slack/event_callback/reaction_added`, `slack/event_callback/none`, `slack/message/reaction_added`, `slack/message/` and an excluded `github/issues/` (empty action). A copy with `slack/mention/none` parses. |
| `TestThePinnedInventoryDistinguishesMissingAndUnvendoredSchemas` | Complete pinned inventory identity and distinct missing/unvendored schema errors. |
| `TestTheGeneratorRefusesARealHost` | Refuse a host other than `example.invalid`, naming it as the refusal prints it: a URL's, an email's, a bot noreply email's and a text's host; a URL's host as the scan reads its authority: with an `_`, a `%2E`, a leading `-` or `.` or a comma in it, a longer name that starts with `example.invalid`, an IPv4 or IPv6 address, in parentheses, before a sentence's period or a backtick, before a space and another host, or with text after its colon or port; a URL's `example.invalid` that a backtick, a `]`, a `\.`, a `\|` or a `"` joins to another name, naming the whole run and the other name; a host right after a bare `@`; a bare host under a country code (`mycompany.de`, `www.evil.de` after a URL, a scheme-relative URL's, one after a URL and a newline), under `.internal` and under `.local`; a file name the exemption list does not hold as written (`notes.md`, `docs.md`, `README.MD`), also in a URL's path (the `notes.md` of `https://example.invalid/o/r/blob/main/notes.md`); a bare host written in Unicode, named as the text writes it (`evil.рф`, `пример.рф`, `evil.中国`, `evil。de`, `evil．de`, and `bücher.de` whole, not as `cher.de`); and a name IDNA cannot convert, named whole (`ab--cd.zz`, whose label has `--` in its third and fourth places). |
| `TestTheGitHubPayloadMatchesItsActionLabel` | The action `none` requires an absent payload `action`, not `none`, an empty string or null; other actions must be present and equal the label. |
| `TestTheGeneratorRefusesATokenShapedString` | Refuse credentials without printing them. |
| `TestTheGeneratorRefusesAURLThatCarriesUserinfo` | Refuse URL userinfo without printing its user or password, each row's user its own: a user alone, a user and password, a port, an email as the user, a raw `@` in the password, punctuation before the `@` with a real host after it, an upper-case URL with a port and a URL in a login field. |
| `TestTheScanPassesTheScrubsURLsInText` | Accept scrubbed URLs in parentheses, brackets, angle brackets, quotes or backticks, as a markdown autolink, in upper case, with a path, a port or both, or followed by a comma, a semicolon, an exclamation mark, a question mark or a sentence's period, a closing parenthesis before the period included, plus SSH URLs and git addresses, `README.md`, the file name the exemption list holds, in a text and in a URL's path (`https://example.invalid/o/r/blob/main/README.md`), and prose in Chinese (`这是测试。这是第二句。`) or Russian (`файл.текст`) whose last label is no top-level domain. |
| `TestTheScanCommandPrintsTheFindingsOfOneBody` | `webhook-corpus scan` on one body: exit 0 and no output for a clean body, exit 1 and `.comment.body: a host other than example.invalid (mycompany.de)` for a bare host, exit 2 for a body that is not JSON. |
| `TestTheGeneratorRefusesAnUnscrubbedLogin` | Refuse unsanitized logins. |
| `TestADerivedPayloadThatFailsItsSchemaIsRefused` | Validate derivations and reject missing required fields or absent upstream schemas. |
| `TestTheManifestNamesEachDerivedPayload` | Source hashes, exact transformations and schema validation for all eight derivations. |
| `TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret` | Every file's hash, every signature and the 10,000 + 291 manifest/index invariant. |
| `TestTheCorpusHoldsItsLargeBodies` | Actual signed JSON files, source shape, minute templates and the `CI-lane phase` subtest's exact bytes and chunks. |
| `TestAProvisionalMixIsNamedSoInTheManifest` | Provisional identity, captured check-list ratio and explicit omitted share. |

The generator's local tests and the session-listener capture do not replace the production reading or the staged read-back proof.
