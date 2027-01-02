# dispatch-compose-credential.sh

The credential proof starts Dispatch from `packages/envoy/deploy/compose/dispatch.compose.yml` against a hub with the NATS auth service.
With `DISPATCH_NATS_TOKEN_DIR` set, the broker verifies Dispatch's identity token and admits its connection.
With the input unset, Dispatch still serves HTTP but the broker refuses its NATS connection with `no_credential`.
A startup failure or disconnected NATS alone does not pass the refusal check.

## Sealed Bazel route

```sh
bazel test --config=ci //scripts:dispatch_compose_credential_live_test
```

This small, short test uses declared binaries and one loaded image; it builds or pulls nothing at test runtime.
It loads its one image inside its own time: Dispatch, the identity issuer, the callout hub and the staging helper all run from `//packages/envoy:dispatch_proof_image`.
That image has the smoke image's account, user, environment and CA certificates, `envoy-dispatch`, and from the smoke image's Debian base only the shell and the few commands that the proof starts.
It is small because the load takes its time from the proof's.
A runner that builds beside the load can take most of a minute for it, so the target carries `exclusive`: Bazel runs it alone, after the builds and the other tests.
`dispatch_proof_shell` in `packages/envoy/image_targets.bzl` lists what it takes from that base: the shell, `cat`, `mkdir`, `rm`, `sleep`, `stat` and `true`, the libraries that they load, and the directory `/tmp`, into which the driver copies the issuer and the hub.
`envoy-dispatch`, the issuer and the hub are built without cgo, so they load no library of the base.
A listed path that the base does not hold fails the image's build, which names the path.
A path that the proof needs and the list lacks fails the proof at the step that needs it, and the message names that step.
The reason, such as `Could not find the file /tmp in container` or `error while loading shared libraries`, is in `command-failure.log` in the test outputs or in the container's log, which the test log prints.
Three of these steps keep no reason: `stage failed to start` (no shell), `reading PID 1's private environment` (no `cat`) and `removing daemon-side token staging` (no `rm`).
It has no web app, so Dispatch serves only its API there, and no `curl`, so the Compose file's own health check fails in it; the driver reads `/healthz` itself.
Bazel starts the PostgreSQL server that the target declares ([Optional servers for a target](../../../docs/testing/bazel-test-services.md)) before the test runs, and stops it when the target ends.
The test refuses a server URL whose host is no loopback address or whose port is outside the machine's local port range.
The test gives the broker an empty database and clones Dispatch's prepared database from the `postgres_dispatch_client` service.
The template already holds the checkout's migrations and search indexes, so both starts can use that schema directly.
Both database commands use the declared `psql` and pass the password in `PGPASSWORD`.
It starts its own real identity issuer, real broker and NATS auth-callout hub, and starts the production Compose Dispatch twice against that same hub.
Three chains run side by side: `Dispatch inputs` creates the Dispatch volumes and databases; `NATS store` provisions the hub's stream and buckets, creates the callout hub's container, starts the issuer and the staging helper, and stages the tokens; the third has Compose resolve the unset-directory start's inputs.
When they have ended, the unset-directory Dispatch starts.
Then three more run side by side: the callout hub and then the broker start, the driver checks the unset-directory start's runtime, and Compose resolves the admitted start's inputs.
When one chain fails, the others stop before their next Docker call or at their next wait step, and the failure names the chain that failed.
Each start has its own Compose project, loopback address, data volume and database, each database cloned from the same template.
The broker, and the bootstrap hub that the stream and buckets are provisioned on, run as processes of the test, straight from its runfiles; the callout hub gets a copy of the bootstrap hub's store.
The issuer, the callout hub and production Compose Dispatch run in containers on the daemon's host network, which is the test's own, so all of them reach each other and that PostgreSQL server on the loopback.
Each start of a program costs time on a busy machine whose image is not in memory, so the driver starts the `docker` client from a copy in its private directory.
The test uses the production entrypoint, image user and read-only token-directory bind.
A staging helper, root in the Dispatch image, copies the token onto the Docker daemon's host, since the sandbox's file paths are not paths on that host.
The token directory holds only `token`, mode 0644, with mode 0755 on the directory and mode 0700 on its parent.
The listener-identity token is staged outside that directory.

The live assertions require a new authenticated `dispatch/` connection and `/healthz` with `"nats": true` for the admitted start.
The unset-directory start must have no `NATS_SERVICE_TOKEN_FILE` in PID 1's environment, remain running, serve `/healthz` with `"nats": false`, and cause a broker `no_credential` refusal.
The test also compares a synthetic dollar-bearing marker in Dispatch's actual database environment and checks Docker's effective limits: 2 CPUs and 2147483648 bytes of memory.
The bounded Docker runner gives Docker and pinned Compose commands what is left of the proof's budget.
The proof ends by the test's timeout less 13 seconds, and teardown ends by 55 seconds or the timeout less 3 seconds, whichever comes first, so teardown has its own time and fits within Bazel's 60-second timeout.
Both limits count from the start of the test's process, and the test's timeout (`TEST_TIMEOUT`) is what is left of Bazel's after PostgreSQL's start.
Sanitized logs and health, connection, refusal and resource summaries are retained in the test outputs.
The test log records phase times and bounded sanitized container logs on failure.
The failure's message tells the proof from its teardown, and each of these is red:

| Message | Meaning |
| :--- | :--- |
| `the proof failed: …` | An assertion, a start or a wait failed, or the proof's own time ended; a teardown that fails too is named after it. |
| `the proof passed, but a container is left: …` | After teardown, Docker still lists a container with the run's ownership label; the message names its role. |
| `the proof passed, but the clean-up ran out of time: …` | Teardown met its own deadline; the message names the step and, where Docker still answered, each container that is left. |
| `the proof passed, but the clean-up failed: …` | Another step of teardown failed, such as the removal of a volume. |

A wait reads the process state of its fixtures when the log stream of one of them ends, so a fixture that stops fails the wait.
The driver also reads the state of every fixture, with Docker's restart count of each container, before it stops the admitted start and again as its last check, so a fixture that stopped or restarted in between fails the proof.
Without a NATS connection, Dispatch waits 5 seconds for NATS and 5 seconds for its list of private projects before it serves.
So the unset-directory start begins before the hub starts, and those waits run while the hub, the broker and the admitted start come up.
The test chooses the hub's loopback address before either starts, as it does for each Dispatch; until the hub listens, Dispatch's NATS client keeps trying.
The hub starts only after the unset-directory Dispatch: a first try that reaches the hub before the broker answers waits for the hub's authorization timeout.
The broker starts after the unset-directory Dispatch, and the admitted container's log must hold no NATS authorization violation from its start until it stops, so a broker `no_credential` refusal is the unset-directory start's.
That start's own log must also hold NATS's `Authorization Violation` answer, as in `envoy nats reconnect attempt failed` with `"error":"nats: Authorization Violation"`.
A hub that does not listen yet gives `"error":"nats: no servers available for connection"` or `"error":"connection refused"` instead, which passes neither check.
The driver checks the runtime of each start (process environment, network, mounts, user, entrypoint and limits) once that Dispatch has logged `dispatch: listening`, a line of the server alone, and so runs as the container's main process: the unset-directory start's while the hub and the broker start, the admitted start's while it connects.
The last check reads that the unset-directory container still runs and never restarted; it does not read those values again.
After the admitted checks, the driver stops the admitted container by its immutable identifier and requires Docker to remove it without force.
Then the unset-directory start must serve HTTP, and its refusal must be in both logs.
The driver then reads the hub's connection list until the stopped admitted start's connections are gone; any other authenticated Dispatch connection in any read fails the proof.
The unset-directory container runs until teardown.
Teardown removes only the run's Compose services, helper containers, volumes and staged path, and ends the broker.
Cleanup retains confirmed immutable container IDs when a later inspection fails, and reconciles uncertain acquisitions only when it can read their ownership labels.
Containers are removed by ID; volumes require fresh ownership validation because their names are not immutable IDs.
Teardown removes the staging path, then every container with one command, then the volumes, and last reads which containers with the run's ownership label are left.
Each of its Docker calls can use the time that is left, less two seconds for each later call of an ordinary teardown.
The confirmed staging helper attempts marker-checked path removal before the containers are removed, including when its running state is unknown.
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

`psql_env` moves the URL's password into `PGPASSWORD` with `pg-url.sh`'s splitter.
The splitter reads a query key as libpq does, with percent escapes decoded and the spaces around it dropped, so `password ` is the password too.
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
The proof keeps an earlier failure status.
If it had succeeded, it exits with the failed Docker removal's status.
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
It also checks that each Dispatch start has its own project, volume, database and address.
It does not prove live credential admission or real Docker collision behavior.
None of these smaller labels substitutes for the live admitted/unset pair.
