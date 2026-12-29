# dispatch-compose-credential.sh

The credential proof starts Dispatch from `packages/envoy/deploy/compose/dispatch.compose.yml` against a hub with the NATS auth service.
With `DISPATCH_NATS_TOKEN_DIR` set, the broker verifies Dispatch's identity token and admits its connection.
With the input unset, Dispatch still serves HTTP but the broker refuses its NATS connection with `no_credential`.
A startup failure or disconnected NATS alone does not pass the refusal check.

## Sealed Bazel route

```sh
bazel test --config=ci //scripts:dispatch_compose_credential_live_test
```

This small, short test uses declared binaries and loaded images; it builds or pulls nothing at test runtime.
It loads its images inside its own time, so Dispatch runs from `//packages/envoy:dispatch_proof_image`: the smoke image's Debian layers, account, user and environment, with `envoy-dispatch` and the web app as its only programs.
Bazel starts the PostgreSQL server that the target declares ([Optional servers for a target](../../../docs/testing/bazel-test-services.md)) before the test runs, and stops it when the target ends.
The test refuses a server URL whose host is no loopback address or whose port is outside the machine's local port range, then creates the broker's and Dispatch's databases there with the declared `psql`, passing the password in `PGPASSWORD`.
It starts its own real identity issuer, real broker and NATS auth-callout hub, then starts the production Compose Dispatch twice against that same hub.
The issuer, broker, NATS hub and production Compose Dispatch use the daemon's host network, where the broker and Dispatch reach that PostgreSQL server on the loopback.
The test uses the production entrypoint, image user and read-only token-directory bind.
A staging helper copies the token onto the Docker daemon's host, since the sandbox's file paths are not paths on that host.
The token directory holds only `token`, mode 0644, with mode 0755 on the directory and mode 0700 on its parent.
The listener-identity token is staged outside that directory.

The live assertions require a new authenticated `dispatch/` connection and `/healthz` with `"nats": true` for the admitted start.
The unset-directory start must have no `NATS_SERVICE_TOKEN_FILE` in PID 1's environment, remain running, serve `/healthz` with `"nats": false`, and cause a new broker `no_credential` refusal.
The test also compares a synthetic dollar-bearing marker in Dispatch's actual database environment and checks Docker's effective limits: 2 CPUs and 2147483648 bytes of memory.
The bounded Docker runner gives Docker and pinned Compose commands what is left of the proof's budget.
Each wait ends by the test's timeout less 13 seconds, and teardown ends by 55 seconds or the timeout less 3 seconds, whichever comes first, so teardown fits within Bazel's 60-second timeout.
Both limits count from the start of the test's process, and the test's timeout (`TEST_TIMEOUT`) is what is left of Bazel's after PostgreSQL's start.
Sanitized logs and health, connection, refusal and resource summaries are retained in the test outputs.
The test log records phase times and bounded sanitized container logs on failure.
The two starts share their run-owned data volume so that Dispatch keeps its generated signing key while a stopped predecessor's database registration expires.
Teardown removes only the run's Compose service, helper containers, volumes and staged path.
Cleanup retains confirmed immutable container IDs when a later inspection fails, and reconciles uncertain acquisitions only when it can read their ownership labels.
Containers are removed by ID; volumes require fresh ownership validation because their names are not immutable IDs.
The confirmed staging helper attempts marker-checked path removal before helper removal, including when its running state is unknown.
The staging parent is created exclusively; path removal refuses a symbolic link or a mismatched ownership marker.
Inspection and cleanup errors remain failures even when other owned resources are removed.
An interrupted run, such as Ctrl-C, can leave its containers and volumes behind: the service wrapper kills the driver before it can clean up.
Bazel's own timeout should not do this: the driver gives itself an earlier deadline, which leaves time to clean up.
The containers and volumes carry the label `dev.legion.dispatch-credential-proof`.
The staging directory, `/tmp/dcc-<16 hex digits>` on the Docker host, can stay too, and it holds copies of both identity tokens.
Remove them only while no other proof runs on that Docker host.

The label runs in the normal affected pull-request CI placement, which provides the isolated Docker daemon described in [Tests that start containers](../../../docs/testing/bazel-test-containers.md).
A Legion issue pod has no Docker and cannot run this live case.
The Docker daemon must be able to run a command in a container whose main process is not root: Dispatch runs as `envoy`, and the test reads the environment of its process with `docker exec`.
The test first runs `/bin/true` in that container.
Where Docker cannot run it, the test fails at "running a command in Dispatch's container", for example with status 128, and `dispatch-compose-credential-live/command-failure.log` in the test outputs holds Docker's message, such as "OCI runtime exec failed".
Read the label's result at the exact tested commit; guard or render tests do not prove live admission.

## Manual VM route

The manual proof uses the full `dev-stack.sh --callout` stack and builds the checkout's Envoy image.
It needs a Linux host with Docker Compose, Go, Bun with the checkout's dependencies installed, psql, curl, jq and Python 3.
The proof requires a successful, complete Docker server-version reply containing a non-whitespace character before it checks Compose, starts the stack or builds the image.
The bounded Docker runner gives the image build 20 minutes and other Docker and Compose commands 30 seconds each.
Its directory binds require the Docker daemon to see that host's paths.
The Docker daemon must also be able to run a command in a container whose main process is not root: Dispatch runs as `envoy`, and the proof reads its environment with `docker exec`.
Run it from a checkout of the head it proves:

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-compose-credential.sh
```

Dispatch's migrations need `vector` and `btree_gin`.
`pg_textsearch` is optional in a database that does not hold it: preload it in `shared_preload_libraries` to rank search by BM25; without it Dispatch uses PostgreSQL's built-in ranking.
Where the database already holds the extension and the server does not preload it, Dispatch refuses to start.
A new database copies `template1`, so it can already hold the extension.
Set `pg_textsearch.compress_segments=off` for version 1.5.1: its compressed posting reader can read beyond a segment and fail reads or vacuum ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584), fixed in 1.6.0).
`packages/envoy/scripts/dev-postgres.sh` starts this configuration and prints its URL.
These settings are the proof server's, not changes to production databases.

The proof creates and drops its own Compose Dispatch database; dev-stack creates and drops two more.
Its DSN must name one loopback host.
Before clients, builds or directory creation, the proof clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` and checks the DSN with `require_loopback_env --reject-sslpassword` from [lib/loopback-dsn.sh](lib/loopback-dsn.md#libloopback-dsnsh).
A `service` key is refused even when empty, and these psql-backed paths also refuse any `sslpassword` key.
Refusals identify the input and reason without printing connection-string values.

`psql_env` moves the password forms that `pg-url.sh`'s splitter recognizes into `PGPASSWORD`.
A libpq-accepted spelling such as the raw query key `password ` is not recognized by that splitter and remains in psql's URL argument.
Python receives the DSN in its environment for the database URL rewrite.
The manual proof serializes libpq's validated settings back into a PostgreSQL URI, replacing only the database and application-name marker, and checks the result with libpq.
The proof writes Dispatch's URL into a private Compose env file, protecting literal dollars from Compose interpolation.
Supply database credentials through the environment: caller-supplied CLI arguments are not private.
Both proof routes use the same environment and limits writers in `lib/dispatch-compose-credential.sh`.
The proof-only override caps Dispatch at 2 CPUs and 2 GiB; production `dispatch.compose.yml` has no new resource default.
Every proof Compose operation, cleanup included, uses that override.

`DISPATCH_COMPOSE_CREDENTIAL_EVIDENCE_DIR` selects the manual evidence directory; when unset the proof creates one and prints its path.
The manual run makes four credential checks:

| Check | Required observation |
| :--- | :--- |
| `render-set` | The production Compose render passes `/run/dispatch-nats/token` and binds the supplied directory read-only, without a token value in the render. |
| `render-unset` | The fallback bind is `/dev/null`; the entrypoint removes the empty token-file setting. |
| `admitted` | Dispatch serves HTTP, reports `"nats": true`, has the token-file path in its process environment, and adds an authenticated `dispatch/` connection. |
| `refused` | Dispatch remains running and HTTP-serving, reports `"nats": false`, has no token-file setting, and causes a new broker `no_credential` refusal. |

A start adds a failed check, `runtime-admitted` or `runtime-refused`, when Docker did not apply the proof's limits, Dispatch did not receive its database URL unchanged, or Docker cannot run a command in Dispatch's container.
It adds `admitted-process` or `refused-process` when the token-file setting of Dispatch's process is not the expected one or could not be read.
Where Docker cannot run a command, both failed checks give Docker's message, the NATS checks of both starts still run, and the proof prints its summary.
A failed check exits 1.
A missing prerequisite, failed image build, stack readiness failure or Dispatch startup failure exits 2.
If Docker does not confirm removal of the Compose project or Envoy image, the proof names the unconfirmed resource and finishes the other cleanup.
The proof keeps an earlier failure status. If it had succeeded, it exits with the failed Docker removal's status.
The evidence directory retains the stack and image-build logs, renders, Compose startup and teardown logs, the image removal log, each start's health and process-setting records, and the connection and refusal evidence.

## Focused safety checks

```sh
bazel test --config=ci //scripts/e2e/lib:loopback_dsn_test
bazel test --config=ci //scripts:dispatch_credential_preflight_test
bazel test --config=ci //scripts:dispatch_compose_credential_render_test
bazel test --config=ci //scripts:dispatch_compose_credential_ownership_test
bazel test --config=ci //packages/envoy/deploy/scripts:compose_nats_token_test
```

The guard label exercises real libpq parsing and the opt-in passphrase policy.
The preflight label executes the three entries and checks that unsafe effective inputs reach no client or build.
The preflight label also checks that a whitespace-only Docker server version prevents the manual entry from checking Compose or starting setup.
The compose rows replace the delegated dev-stack with a recording stand-in; the dev-stack rows execute the real script.
The no-daemon render label uses the shared writer and both pinned Compose versions to check dollar preservation and proof limits.
It also executes the manual entry through URI construction to check that unrelated libpq settings survive: every case on Compose 2.40.3, and the encoded-space and encoded-byte cases again on 2.12.2, since URI construction does not depend on the Compose version.
`compose_nats_token_test` checks the production directory bind, `/dev/null` fallback and executed entrypoint on both Compose versions.
The ownership label exercises the live driver's acquisition and cleanup methods through a controlled Docker transport, with actual staging-directory operations on private scratch storage.
It checks collisions, partial starts, post-acquisition inspection failures, staging-helper state, marker and symlink refusal, name replacement, the `psql` call that creates the databases, the refusal of a remote database host, and the message kept when Docker cannot run a command in Dispatch's container.
It does not prove live credential admission or real Docker collision behavior.
None of these smaller labels substitutes for the live admitted/unset pair.
