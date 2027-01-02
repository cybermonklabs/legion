# lib/host-records-stack.sh

The isolated service stack started by the [relay driver](../host-records-relay.md) and [pod driver](../host-records-pod-kind.md).
Run it as `bash scripts/e2e/lib/host-records-stack.sh <work>`; the shared TypeScript entrypoint owns its stdin and lifetime.

`HOST_RECORDS_HOSTS` names the selected hosts.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server on which the proof may create and drop databases.
The helper creates separate scratch Dispatch and session databases and never uses the shared sessions database.
It builds the required Go services, or copies source-matched executables from `HOST_RECORDS_PREBUILT_DIR`, and records their hashes.
Claude packaging and installation run only when Claude is selected.
`HOST_RECORDS_CLAUDE_PACKAGE` names the [package files](host-records-claude-version.md) that install Claude Code, and `HOST_RECORDS_CLAUDE_VERSION` the version that the executable must print.
Local Claude runs select the `linux-x64` or `linux-arm64` optional-package binary directly; the main package's command remains a placeholder with install scripts disabled.
`HOST_RECORDS_BASE` unpacks and installs the exact base tree for upgrade schedules and builds its Dispatch binary.
The [local startup command](../host-records-relay.md#local-keeper-startup-check) uses this same installation and packing path.
With `--host claude` it selects Claude alone and uses the source-matched `legion` binary for its real loopback launcher and keeper.

NATS, two listeners and scratch Dispatch run under the shared rig's process tracking.
One listener takes the sessions; the other has Dispatch's machine id and serves the endpoints at which Dispatch asks for sessions over NATS, so Dispatch still reads them while `listener-stop` holds the first one down.
The run sends to no role, so no role service runs.
The base Dispatch runs with `DISPATCH_SESSION_DELIVERY=envoy`, which makes it ask at the same endpoints.
The listener is built with a two-second cycle in place of one minute (`presenceIntervalBuild`), so that its expiry walk keeps ahead of the mail that a schedule lets expire.
Pi or Codex selection also starts the loopback fixture broker and configures broker verification.
Codex selection adds NATS auth-callout keys and `calloutd`; no-auth proof peers remain separate from token-authenticated sessions.
Dispatch also accepts calls signed for its port at `127.0.0.2` to `127.0.0.32`, where a schedule can put a [route](host-records-dispatch-gate.md) before it.
In a pod run NATS, the listener and Dispatch get a forward each on `HOST_RECORDS_ADVERTISE_HOST`, and the services themselves stay on loopback.
The helper atomically publishes service URLs, private DSN file paths, executable paths and broker/monitor locations in `<work>/rig.json`.
Only the owner can read that file, because it also holds the run's agent token.
The session and Dispatch DSN files contain `postgres://` URLs, which the TypeScript readers, Oh My Pi and pod launcher parse as URLs.
The helper derives each database with `run_database_url_env`, reads its fields with `host_and_keywords` from the [loopback DSN helper](../../lib/loopback-dsn.py), and serializes the URL.

Stdin accepts `stop` or JSON commands with an `id` and `operation`.
Operations are `snapshot`, `restore-head`, `restore-base`, `listener-stop`, `listener-start`, `listeners-pause` and `listeners-resume`.
The last two stop and continue both listeners at once, because the scratch Dispatch's listener walks the stream too.
Each completed command atomically writes `command-<id>.json` with `ok: true`.
Cleanup stops the services it tracked and drops only the databases it created, including its optional snapshot.
Logs, hashes and rig evidence remain under the supplied work directory and must stay private.
