# CI job inputs

This package provides raw answer envelopes, GitHub transports, pacing decisions and fixture scrubbing.
It does not discover or count jobs.
The `ci-jobs` command currently exposes only `scrub`.

## Answers and transports

`Answer` keeps the response status, canonical response headers and the JSON body, or `body_text` when the body is not JSON.
The collector supplies `seq`, `installation`, `purpose` and the identifiers of the read.
`EncodeAnswer` writes one JSON object per line.
A streaming reader retains its own `json.Decoder` and decodes `Answer` values until EOF.
`DecodeAnswer` is for a single envelope.
The rate helpers read the limit, remaining allowance, reset, `Retry-After`, and the `next` and `last` links.

All routes implement `Transport.Get(context.Context, call)`.
HTTP refusals remain answers, including a non-2xx response from a subprocess that exits unsuccessfully.
A `ReadError` distinguishes a transport failure from a refusal before a request and a spent session budget.
Its kind, detail and retry time also remain in the answer for persistence.

- `GHTransport` runs `gh api -i <call>` with a configurable binary, environment, working directory and command runner.
  Its working directory must exist outside a Git or Jujutsu checkout, including through symlinks.
  Legion's wrapper otherwise chooses the checkout owner's installation for an ownerless API call.
  The parser accepts CRLF headers, HTTP/2 status lines, repeated headers, informational responses and an HTTPS proxy's CONNECT response.
  A spent session budget pauses until the renewal printed on stderr, or the next UTC hour if that time cannot be parsed.
  An exit-2 refusal from Legion's wrapper stays a refusal rather than a transport retry.
- `Router` sends a repository to `GHTransport` when its owner has a directory under `OwnersDir`, defaulting to `LEGION_GH_OWNERS_DIR`.
  It follows the owner symlinks in Kubernetes projections, ignores hidden projection directories and files, and sets that owner's `GH_CONFIG_DIR` without changing the caller's environment.
  Other owners use `BrokerTransport`.
  The operator must supply the deployment's broker profile in `BrokerTransport.Profile`; no deployment profile is built in.
  An empty profile or one outside `^[A-Z][A-Z0-9_]*$` is refused before any command runs.
  That route passes the API path as a shell argument, consumes the granted credential inside the broker command and unsets it before running curl.
  A broker refusal remains unread with its reason.
- `NewHTTPTransport` is the in-process route for a batch started inside a `GITHUB_READ` broker grant.
  It reads `GITHUB_READ` once and unsets it immediately, before the caller starts any subprocess.
  The client uses `http.ProxyFromEnvironment` and Go's certificate handling, including `SSL_CERT_FILE`.
  Requests carry the bearer only in memory, the GitHub JSON Accept header and API version `2022-11-28`.
  The default client does not follow redirects.
  No request headers are saved, and the bearer is removed from error text and any response field that echoes it.

## Pacing

Construct a `Pacer` with an injected `func() time.Time` and the installation's saved `PaceState`.
Call `BeginBatch`, then `Before` before each request and after each backoff, and `Observe` on every response or failure.
The caller acts on the returned `Decision`; the pacer neither sleeps nor reads GitHub.
Persist `PaceState` with collection progress.
When the local state is missing and progress is restored from an upload, call `ResumeFromUpload` once before the batch.
It records why the installation must remain paused for a full hour: a lost batch may have made calls that the uploaded state does not record.
The own-call count is zero after that guard expires.
A local-state resume does not add this pause, and the guard does not bypass a recorded secondary-limit stop.

- Count this collector's calls per reset window, never `X-RateLimit-Used`.
  Stop at 20% of the limit read from the response, or when remaining allowance is below half that limit.
  A reset clears the own-call count; the end of a secondary-limit pause alone does not.
  `Before` enforces both thresholds after every response classification, including an omitted read or a transient failure, and after a saved-state resume.
  A missing reset header retains a known future reset; otherwise the attempt records a conservative boundary one hour later.
  That boundary is persisted rather than restarted by each batch.
  `RemainingKnown` distinguishes a reading in this window from the last window's cached remaining count; a reset clears it.
  The allowance gate never shortens a longer retry, secondary-limit or uploaded-state pause.
- A primary limit or a `Retry-After` response pauses until the later of its reset and retry time.
  A session-budget refusal pauses until its renewal without counting a request or increasing the transport backoff.
- A 5xx response or transport failure backs off for 2, 4, 8, 16 and 32 seconds.
  After the fifth backoff, end the batch with exit 10 and `next_at` five minutes later.
- A secondary-limit body without those headers, or a 429, pauses for 60, 120, 240, 480 and 960 seconds.
  The streak survives batches.
  The sixth saves the stop and its answer with exit 20.
  `Before(false)` refuses further reads; an explicit `Before(true)` clears that stop and streak.
  A successful response clears the secondary-limit streak.
- Other 403 responses and a repository's 404 make the repository unreadable without retrying it.
  A jobs or attempt 404 omits the entire run and asks for one run read to identify the cause.
  A check-runs 422 omits that SHA from the sample.
- At 170 seconds the batch ends with exit 10 and `next_at` now.
  `Done` exits 0 when the caller has resolved all work, including recorded omissions and refusals.
  `SaveFailed` exits 1 with `Commit` false: no progress from that unsaved batch may be counted.

## Scrubbing fixtures

```sh
ci-jobs scrub -kind <kind> -in <raw-file> -out <scrubbed-file>
```

Kinds are `environments`, `deployments`, `deployment-statuses`, `approvals`, `installation-repositories`, `github`, `daemon-log`, `logging-json`, `prometheus` and `monitoring`.
GitHub answer kinds take the full `gh api -i` shape, not just its JSON body.
The other kinds take their writers' JSON or JSON-line output.
Unknown kinds and malformed input fail before the output is written.

The scrub keeps the fields its readers parse and drops other fields.
Names and IDs become deterministic placeholders, so related files retain their joins without a private mapping file.
Deployment status URLs retain the `/actions/runs/<id>/job/<id>` shape.
Installation repository names are opaque, even when one of the listed repositories is public.
Production log labels and resources are dropped; Prometheus retains only `pod` as `server-<n>` and `stream_name`; Monitoring retains metric types and point intervals and values.

`testdata/captured/README.md` lists every capture, command, UTC time, status, scrub and derivation.
The pinned public webhook examples retain their original bytes and use an explicit allow-list of their documented example accounts and public hosts.
`TestNoCapturedFixtureNamesAPrivateAccount` checks every captured file and includes a private-account negative control in a temporary directory.
All tests use local fixtures, injected clocks and fake executables or command runners; they need no credentials or external network.
