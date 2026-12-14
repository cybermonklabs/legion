# issue-create-clients.sh

This proof runs the real Dispatch server, the real secrets broker, the built dashboard in Chromium, the repository's `dispatch` command and the verified previous released CLI.
Only the external identity providers are local fixtures.
No trusted identity header, dev sign-in cookie, stub broker, direct consent POST, synthetic DOM event, direct Settings PATCH or hand-written token row replaces a real client action.

## Run on a build runner

Do not run this proof in an issue pod.
Use Linux with Go from `packages/envoy/go.mod`, the repository's Bun version, Git, tar, patch, curl, openssl, Python 3, sha256sum, libpq, Chromium's OS libraries and a loopback PostgreSQL server with pgvector.
The database login must create and drop databases.
The shell entry point checks the loopback host before starting any process.
`TMPDIR` may be omitted on a hosted runner, where `RUNNER_TEMP` supplies its scratch directory.

```sh
cd /path/to/checkout
export TMPDIR=/path/to/private/scratch
export LEGION_TEST_PG_DSN='postgres://<user>:<password>@127.0.0.1:<port>/<database>?sslmode=disable'
export ISSUE_CREATE_CLIENTS_EVIDENCE_DIR=/path/to/results/issue-create-clients
bash scripts/e2e/issue-create-clients.sh
```

The script registers in `.github/e2e-scripts.json` under `hosted`, so `.github/workflows/e2e.yaml` runs it on demand through:

```sh
gh workflow run e2e.yaml --ref <branch> -f script=issue-create-clients
```

The nightly run and an explicit `e2e` label selection also run it.
It never runs automatically on push or pull-request synchronization and is not a required check.

The script builds the pre-migration producer, the candidate Dispatch server, the candidate broker, the dashboard bundle and one Go driver binary.
It reuses that compiled driver and producer for the baseline and all nine independent controls.
Controls run serially.
Each real-process run keeps the receiver proof's `-test.timeout 12m` bound.
The registration's 45-minute outer limit permits twice the 1350-second elapsed time of one complete off-pod run; its timed stages totaled 1323 seconds.
That run passed the baseline and the eight controls the script then held; the ninth, `guard-person`, adds one Dispatch build and one live run.
This is one observation, not a percentile or a GitHub-hosted measurement.
Before nesting the work and Go test directories, the launcher creates one short mode-0700 browser temporary directory directly below its original `TMPDIR`.
It passes this path through the private proof input and overrides `TMPDIR` only in Chromium's child environment, keeping Chromium's Unix socket path short.
The driver and CLI keep their existing private `HOME` and `TMPDIR`.
Go uses `GOCACHE` and `GOMODCACHE` when supplied, otherwise caches below `TMPDIR`.
Bun uses `BUN_INSTALL_CACHE_DIR` and Playwright uses `PLAYWRIGHT_BROWSERS_PATH` below `TMPDIR` when unset.
Missing `node_modules` runs `bun install --frozen-lockfile --ignore-scripts`.
No container, deployed service or private credential is needed.

`BASE_COMMIT` selects the compatible pre-migration producer, defaulting to `8d2eb38266121b187acf5710b430b5fb2e18a838`.
That binary must support the real consent and personal-token APIs and must not carry migration `20261211035406`.
`BASE_BIN`, `DISPATCH_BIN`, `BROKER_BIN`, `WEB_DIST`, `CHROMIUM` and `RELEASED_CLI_TGZ` can supply existing inputs.
The controls still rebuild the components their patch touches from a private source copy.
`--baseline-only` runs the real client matrix without the controls and does not represent the complete check.

## Previous released CLI

The script downloads the public `@sjawhar/pi-envoy@21.115.0` archive from `https://registry.npmjs.org/@sjawhar/pi-envoy/-/pi-envoy-21.115.0.tgz` unless `RELEASED_CLI_TGZ` supplies a local copy.
Before extraction, it verifies the SHA-512 integrity digest `sha512-iDbSXee8QG900/jx+Y40aPp9HnapRW9UbBJ4ueBUjZpjpg11muy//PwT1BmcLP8BjW2R7gMcjWP7cnhaxTa+ng==` and checks `package/package.json` for `@sjawhar/pi-envoy` at `21.115.0`.
The driver runs the extracted `package/bin/dispatch`, which executes `package/dist/dispatch.js` and sends `User-Agent: dispatch/21.115.0 (@sjawhar/pi-envoy)`.
Candidate Dispatch and broker binaries are unreleased source builds and are recorded by commit and binary SHA-256 rather than fabricated release versions.

## Cases

`TestIssueCreateClientsLive` uses `storetest.Empty`, `startDispatchProcessWith` and `issueCreateBroker` on one loopback database across three real server boots.

1. The pre-migration producer boots first without migration `20261211035406` and mints all five old writing-token scope sets through `POST /api/v1/me/agent-tokens`, with no manual `agent_tokens` row seeding.
These seed requests and their producer answers keep the old `person` word.
The driver snapshots every row of `agent_tokens` and `agent_read_tokens` before the upgrade, with its id, name, owner, prefix, token hash, creation, last-use and revocation fields.

2. The candidate server boots with `DISPATCH_ISSUE_CREATE_SCOPE=off` and applies migrations `20261211035406` and `20261211114441`.
Every row must equal the snapshot, except that a row holding `person` gains the missing words of its table's expansion, appended in order.
For `agent_tokens` those words are the ten resource scopes and `issue-create`; for `agent_read_tokens` they are the ten resource scopes.
A row without `person` and every identity, hash and lifecycle field stay byte-for-byte equal.
The published snapshots name only each row's table, id, name and scopes.
The verified released `@sjawhar/pi-envoy@21.115.0` CLI creates one issue per old token.
For each token, the head's stored row holds the expanded set, while its token lists and `whoami` name that set without `person`.
The driver records the wire status, user agent, issue list, actor metadata and durable counts.

3. The candidate server boots with `DISPATCH_ISSUE_CREATE_SCOPE=on` and the built dashboard behind a streaming-capable Go reverse proxy.
Chromium navigates `/auth/start` through the local OIDC issuer to `/auth/callback` and keeps that cookie context for machine consent and Settings.

4. Normal `dispatch login --device --person <fixture person> --scope issue-create` prints a device code.
The browser opens `/credentials/machine`, types the code, runs Look up, confirms only `Create issues` is offered and selected, approves it and records the exact broker introspection and `whoami` scopes (`["issue-create"]` only, no `person`, `approve` or `p0`).
That real DPoP-bound broker credential creates once through `/api/v1/issues` and once through `/api/v2/issues`.

5. Through both `/api/v1/me/agent-tokens` and `/api/v2/me/agent-tokens`, the person mints an `issue-create`-only token, verifies stored scopes and creates through both issue APIs.
The person removes the grant through each token-edit API, verifies stored scopes are empty and requires both issue APIs to return 403 `ISSUE_CREATE_SCOPE_REQUIRED` with unchanged state.
The person restores `issue-create` through each token-edit API, verifies stored scopes and requires both issue APIs to create once.

6. In the real Settings editor on `/settings`, the person starts with an `issue-create`-only token, keeps `Create issues` selected, ticks `Messages` and then unticks `Messages`.
The driver captures both real PATCH responses and verifies stored scopes after each autosave (`["messages", "issue-create"]` then `["issue-create"]`).
The person then unticks `Create issues`: the saved and stored set is empty, and both issue APIs return 403 `ISSUE_CREATE_SCOPE_REQUIRED` with a challenge naming `issue-create` and unchanged state.
The person ticks `Create issues` again: the stored set is `["issue-create"]`, and both issue APIs create once.

7. Through both token APIs, requesting `["read", "issue-create"]` must return 400 `TOKEN_SCOPES_INPUT` and leave both `agent_tokens` and `agent_read_tokens` collections and counts unchanged.

8. With an `issue-create`-only token, attempting priority 0 on both issue APIs must return 403 `OAUTH_SCOPE_REQUIRED` naming `p0` and create no issue.
Attempting personal-token minting on both token APIs with that token must return 403 and mint no token.
Child creation under an ordinary parent succeeds on both issue APIs, child creation without a priority under a P0 parent returns 403 naming `p0`, and creation into a missing project returns 404 `NOT_FOUND` with unchanged state.

9. Minting `["read"]` and the ten resource scopes through the real token API stores a read-only token.
The read trigger also stores `person` for the earlier build; the token API answer, its lists and `whoami` name `read` and the ten resource scopes without `person`.
Posting issues through both issue APIs must return 403 `READ_ONLY_TOKEN` with unchanged issue, link, event and graph counts.

## Controls

Each patch under `scripts/e2e/testdata/issue-create-clients-*.patch` mutates one production rule in a private source copy and is reversed after its run.
Each control must compile (and typecheck for TypeScript mutants), retain real browser authentication and the unrelated public project read, and fail its named live assertions.

| Patch | Mutation | Required failed live assertions |
| --- | --- | --- |
| `signin-scopes` | Removes `issue-create` from advertised `DISPATCH_SIGN_IN_SCOPES` while keeping the separate `DispatchSignInScope` type | `cli-consent-grants-exactly-issue-create` |
| `old-constraint` | Mutates the effective `agent_tokens_scopes_check` in migration `20261211114441`, admitting `issue-create` only beside legacy `person` as before the widening; legacy rows still expand | `api-v1-mint-issue-create-only`, `api-v2-mint-issue-create-only` |
| `edit-drops` | Drops `issue-create` in `updateAgentTokenScopesFrom` (shared by v1 and v2 token PATCH) | `api-v1-restore-stored`, `api-v2-restore-stored`, `api-v1-restored-v1-creates-once`, `api-v1-restored-v2-creates-once`, `api-v2-restored-v1-creates-once`, `api-v2-restored-v2-creates-once` |
| `read-beside` | Omits `issue-create` from `tokenScopes` read-beside-write refusal | `api-v1-read-plus-issue-create-refuses`, `api-v2-read-plus-issue-create-refuses` |
| `p0` | Lets `issue-create` pass `makesP0WithoutScope` | `issue-create-only-v1-p0-refuses`, `issue-create-only-v2-p0-refuses` |
| `mint-authority` | Treats `issue-create` as the `approve` scope the personal-token mint routes require | `issue-create-only-v1-mint-refuses`, `issue-create-only-v2-mint-refuses` |
| `read-only` | Removes the read-only write fence in `refuseLimitedToken` | `read-plus-resources-v1-write-refuses`, `read-plus-resources-v2-write-refuses` |
| `settings-drops` | Drops `issue-create` from the scope list saved by `AgentTokensSection` | `settings-tick-messages-real-patch`, `settings-tick-messages-stored`, `settings-untick-messages-real-patch`, `settings-untick-messages-stored`, `settings-final-v1-creates-once`, `settings-final-v2-creates-once` |
| `guard-person` | Makes `refuseIssueCreateWithoutScope` read the person mark (`ActsAsPerson`) in place of the `issue-create` scope | `settings-unticked-v1-refuses`, `settings-unticked-v2-refuses` |

## Evidence, screenshots and credential safety

`ISSUE_CREATE_CLIENTS_EVIDENCE_DIR` holds `versions-and-hashes.txt`, `timings.tsv`, the baseline and control logs, before/after token snapshots that name only each row's table, id, name and scopes, credential-checked process logs and safe screenshots (`machine-consent.png`, `settings-before.png`, `settings-tick-messages.png`, `settings-untick-messages.png`, `settings-untick-create.png`, `settings-retick-create.png`).
Private scratch stays outside the evidence directory at mode 0700 with secret files at mode 0600 and is removed on exit.
Chromium's short temporary directory also stays outside evidence and is removed by the same exit cleanup on success, failure or interruption.
No browser trace, HAR, video, storage dump or raw subprocess diagnostic is exported.
Screenshots capture only the consent section or the token row's scope cell and mask `#machine-code`, `code`/`pre` elements and any `dsp_` prefix cell.
Both the TypeScript driver and the Go proxy capture every known and newly minted token, prefix, cookie, OAuth code/state and key into private `secrets.json`, including unexpected mints under a mutant control.
Failure diagnostics are screened in full against known credentials and token/key shapes before any text is removed or truncated; a match withholds the whole message.
Otherwise, diagnostics omit Chromium's `<launching>` command lines and URL queries before the existing 800-character display bound.
Before exporting structured output or process logs, the Go driver rejects any byte sequence matching a token/key shape or any recorded secret.
Short database passwords are checked in DSN context (`user:password@` and `password=<value>`), and bare passwords are checked when at least 8 characters long.
Both shell entry points use [`lib/print-log.sh`](lib/print-log.md) to copy each sanitized log in full, restoring blocking output and propagating a copy failure.

A complete result requires executing the baseline and all nine independent controls on the same candidate tree.
