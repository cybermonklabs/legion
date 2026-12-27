# dispatch-compose-credential.sh

The live proof that Dispatch started from `packages/envoy/deploy/compose/dispatch.compose.yml` presents its NATS identity token to a hub behind the NATS auth service, which admits it, and that with `DISPATCH_NATS_TOKEN_DIR` unset the auth service refuses its connection.
It is the credential part of check `c-compose-credential`: part (1), the compose render, and its compose negative control.

It needs a Docker daemon with Compose that builds images and binds the host's own directories, which a Legion issue pod lacks and CI's isolated test Docker does not give, so it runs on a Linux VM ([Running end-to-end proofs](running-proofs.md#proof-scripts)).
On that host, with Docker, Go, bun (after `bun install`), psql, curl, jq and python3, run it from a checkout of the head it proves:

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-compose-credential.sh     # → "dispatch-compose-credential: 4 of 4 checks passed", exit 0
```

The PostgreSQL server needs the extensions Dispatch migrates with, `vector` and `btree_gin`, and preloads `pg_textsearch` (`shared_preload_libraries`) with `pg_textsearch.compress_segments=off`, so that Dispatch ranks search by BM25; `packages/envoy/scripts/dev-postgres.sh` starts such a server and prints its URL.
The run creates one database of its own on it for the compose Dispatch, and `dev-stack.sh` two more, and drops all three, so the DSN must name a server on this host's loopback: before it starts anything, the run clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` and refuses any other DSN with [`lib/loopback-dsn.sh`](lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_env`.
It gives `psql` the DSN through `lib/loopback-dsn.sh`'s `psql_env`, which passes its password in the environment, and Python the DSN in its environment to name the run's database in it, and it writes that URL to Dispatch's `DATABASE_URL` in the run's own compose env file, so no password reaches a process's arguments.
`DISPATCH_COMPOSE_CREDENTIAL_EVIDENCE_DIR` names the directory it writes its evidence to; unset, it makes one and prints its path.

## What it runs

1. It starts `packages/envoy/scripts/dev-stack.sh --callout` from the checkout: the hub behind the NATS auth service in two brokers, with dev-oidc-issuer writing a token for Dispatch's account, which `BROKER_NATS_SERVICES` lists as `dispatch/dev-stack-dispatch`.

2. It builds the Envoy image from the checkout with the compose file's own build (`docker compose build dispatch`).

3. It copies dev-stack's token for Dispatch as `token`, mode 0644, into a new directory of mode 0755 that holds nothing else, under a directory of mode 0700, and starts Dispatch within that token's lifetime.

4. It creates a database for the compose Dispatch on the PostgreSQL server, and starts Dispatch from the compose file two times against dev-stack's hub, listener and that database, with `docker compose up -d`.
   Before each start it runs the check that `scripts/up-dispatch.sh` and the auto-deployer run (`nats_token_dir_refusal`), which must take the run's settings.

## Checks

| check | what it holds |
| :--- | :--- |
| `render-set` | `docker compose config`, with placeholder values and no settings file, and `DISPATCH_NATS_TOKEN_DIR` naming the token's directory, gives the `dispatch` service `NATS_SERVICE_TOKEN_FILE=/run/dispatch-nats/token` and binds that directory read-only at `/run/dispatch-nats`, and the render holds no token value |
| `render-unset` | the same render with `DISPATCH_NATS_TOKEN_DIR` unset gives `NATS_SERVICE_TOKEN_FILE` empty, which the entrypoint removes, and binds `/dev/null` read-only at `/run/dispatch-nats` |
| `admitted` | Dispatch started with `DISPATCH_NATS_TOKEN_DIR` set serves `/healthz` with `"nats": true` within 120 seconds, and the hub's `/connz?auth=true` lists more connections admitted as `dispatch/…` than before it started; its process's environment holds `NATS_SERVICE_TOKEN_FILE=/run/dispatch-nats/token` |
| `refused` | Dispatch started with `DISPATCH_NATS_TOKEN_DIR` unset serves `/healthz` with `"nats": false`, and within 150 seconds its own container log names `authorization violation` and, after its start, a broker logs `natscallout: refused NATS connections` with `no_credential`, whose first detail names the refusal (`no credential this hub admits`); its process's environment holds no `NATS_SERVICE_TOKEN_FILE` |

The run fails, exit 1, where a check fails: where Dispatch with the token is not admitted, or Dispatch without it is.
It refuses, exit 2, where Dispatch itself does not start or stops, where the image does not build, or where `dev-stack.sh` is not ready within 20 minutes.

## Evidence

The evidence directory holds `dev-stack.log` and the stack's own logs (`stack-logs/`, the brokers' and natsd's among them), `image-build.log`, both renders (`render-set.json`, `render-unset.json`), each start's `compose-up-*.log`, `dispatch-container-*.log`, `healthz-*.json` and `process-env-*.txt`, Dispatch's `dispatch-refused.log` line, the hub's `connz-admitted.json`, the broker's `refusal.log` line, and the scripts' check output for each start (`scripts-check-*.txt`, empty where it takes the settings).
