# The webhook load corpus (`loadtest/cmd/webhook-corpus`)

`webhook-corpus` makes signed GitHub and Slack deliveries for webhook replay tests.
It writes 10,000 deliveries at a mix file's shares and body sizes, plus 291 supplemental `check_run` bodies.
The supplemental bodies include two minute templates and the failing-CI-lane phase's 604,604,194 bytes.
Inputs are scrubbed recorded GitHub examples, Slack's published callback, eight schema-checked GitHub derivations and a Slack mention derived from that callback.
The `mix` subcommand builds a mix file from a Prometheus traffic read.
The `scan` subcommand runs the scan the generator runs on its inputs on one JSON body; `scripts/scrub-github-fixture` runs it on each body it would write.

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
| `-slack` | `scripts/fixtures/slack` | Slack's published callback, `event_callback.json`, the source of each Slack kind (`slackBodies` in `slack.go`): `message` uses it as published, and `mention` is derived from it in the corpus. |
| `-schemas` | `loadtest/cmd/webhook-corpus/schemas` | octokit/webhooks' JSON schemas at that commit that the derived payloads are checked against. |

The same mix file, payloads, schemas and seed give the same bytes: two runs into two directories leave `diff -r` empty.
The run prints the manifest's sha256 on its last line.
The committed provisional mix produces 10,301 files: 10,291 bodies, eight derived payloads, the index and the manifest.

## Scan one body

```bash
go run ./loadtest/cmd/webhook-corpus scan <body.json>
```

`webhook-corpus scan [<body.json> | -]` reads one JSON body from the file, or from standard input with no argument or `-`, and takes no flag.
It runs the same scan the generator runs on each payload it reads and prints each finding on standard output, one a line, as `<field>: <what>`: the field is a jq path, as the generator's refusals name it, with no file name in front, as in `.comment.body: a host other than example.invalid (mycompany.de)`.
It exits 0 when it found nothing, having printed nothing, 1 when it found something, and 2 on a usage error, a file it cannot read or a body that is not one JSON value.
`scripts/scrub-github-fixture` runs it on each body it would write and refuses what it finds, so one rule refuses a host in both programs.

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
| `session-capture-2026-12-11-seed-1-15edc0b6` | `captured-mix.json`, built from `testdata/prometheus/session-capture.json` | `45a8a5ea93a409f90cf4b97189f8227672460f29c0d08206c5ee918828ecbcc5` | `1797005520730509` |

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
GOMAXPROCS=2 go test -tags testhooks -count=1 -p=1 -parallel=1 -run '^TestTheGeneratorRefusesARealHost$' ./loadtest/cmd/webhook-corpus
```

Use the same flags with each name below.
No test writes a corpus.
A subtest of a refusal test generates from the provisional mix's direct pairs of its planted file: those recorded in that file, not those derived from it.
Every run also loads `check_run/completed`.
Two subtests, one for each route, run the whole mix instead, so that one refused payload among thirty still stops the run.
Whole-package suites run in CI, not an issue pod.

| Test | Behavior |
| --- | --- |
| `TestTheGeneratorRefusesNoScrubbedPayload` | Read and scan every payload of the provisional mix and the generated Slack mention, refuse none of them, and stop at an output directory that holds a file. |
| `TestTheGeneratorNamesEveryRefusedPayloadOfTheMix` | Plant a login, an email's host, a URL's userinfo and a Slack host in four recorded files of the whole provisional mix at once, and want each file's own finding, a finding of the payload derived from one of them, and no manifest. The output directory holds a file, so the findings show that the generator scans before it looks at the directory. |
| `TestTheGeneratorRefusesARealHost` | Refuse a host other than `example.invalid`, naming it as the refusal prints it: a URL's, an email's, a bot noreply email's and a text's host; a URL's host as the scan reads its authority: with an `_`, a `%2E`, a leading `-` or `.` or a comma in it, a longer name that starts with `example.invalid`, an IPv4 or IPv6 address, in parentheses, before a sentence's period or a backtick, before a space and another host, or with text after its colon or port; a URL's `example.invalid` that a backtick, a `]`, a `\.`, a `\|` or a `"` joins to another name, naming the whole run and the other name; a host right after a bare `@`; a bare host under a country code (`mycompany.de`, `www.evil.de` after a URL, a scheme-relative URL's, one after a URL and a newline), under `.internal` and under `.local`; a file name the exemption list does not hold as written (`notes.md`, `docs.md`, `README.MD`), also in a URL's path (the `notes.md` of `https://example.invalid/o/r/blob/main/notes.md`); a bare host written in Unicode, named as the text writes it (`evil.рф`, `пример.рф`, `evil.中国`, `evil。de`, `evil．de`, and `bücher.de` whole, not as `cher.de`); and a name IDNA cannot convert, named whole (`ab--cd.zz`, whose label has `--` in its third and fourth places). |
| `TestTheGeneratorRefusesATokenShapedString` | Refuse credentials without printing them. |
| `TestTheGeneratorRefusesAURLThatCarriesUserinfo` | Refuse URL userinfo without printing its user or password, each row's user its own: a user alone, a user and password, a port, an email as the user, a raw `@` in the password, punctuation before the `@` with a real host after it, an upper-case URL with a port and a URL in a login field. |
| `TestTheScanPassesTheScrubsURLsInText` | Accept scrubbed URLs in parentheses, brackets, angle brackets, quotes or backticks, as a markdown autolink, in upper case, with a path, a port or both, or followed by a comma, a semicolon, an exclamation mark, a question mark or a sentence's period, a closing parenthesis before the period included, plus SSH URLs and git addresses, `README.md`, the file name the exemption list holds, in a text and in a URL's path (`https://example.invalid/o/r/blob/main/README.md`), and prose in Chinese (`这是测试。这是第二句。`) or Russian (`файл.текст`) whose last label is no top-level domain. |
| `TestTheScanCommandPrintsTheFindingsOfOneBody` | `webhook-corpus scan` on one body: exit 0 and no output for a clean body, exit 1 and `.comment.body: a host other than example.invalid (mycompany.de)` for a bare host, exit 2 for a body that is not JSON. |
| `TestTheGeneratorRefusesAnUnscrubbedLogin` | Refuse unsanitized logins. |
