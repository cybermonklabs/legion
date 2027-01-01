# Pi Envoy diagnostic scripts

## smoke-delivery.sh

Real end-to-end delivery smoke test against the *installed* pi-envoy plugin.

### Usage

```bash
cd packages/pi-envoy/scripts && ./smoke-delivery.sh
```

Env overrides:

- `ENVOY_URL` — Envoy listener base URL (default `http://127.0.0.1:9020`).
- `OMP_BIN` — the `omp` binary to run (default `omp`, resolved on `PATH` —
  the dotfiles wrapper that injects provider auth).

Run from a host with:

- A live Envoy listener reachable at `ENVOY_URL`, with NATS behind it.
- The `pi-envoy` plugin installed for every `omp` session on the
  machine, materialized at
  `~/.omp/plugins/node_modules/@sjawhar/pi-envoy`.
- A configured model provider: the script makes a real model call inside the
  spawned session, so it costs tokens and needs live credentials.

## smoke-btw.sh

Real targeted Dispatch smoke against the installed plugin.

### Usage

```bash
cd packages/pi-envoy/scripts && MODE=btw DISPATCH_SMOKE_ISSUE=CORE-1 ./smoke-btw.sh
```

Set `MODE=btw` (the default) for an ephemeral reply, or `MODE=steer` to prove the primary-turn
delivery path. `ENVOY_URL` defaults to `http://127.0.0.1:9020` and `OMP_BIN` defaults to `omp`.
`DISPATCH_SMOKE_ISSUE` names the open issue that will receive the smoke card.

The script requires live Envoy, Dispatch, and model credentials; it is never a fake-listener test or
a CI step. A 404 from the targeted message path prints `SKIP` and exits zero, meaning the server does
not support targeted messages. A `400 ACTOR_KIND` on a bearer run prints `SKIP` too, meaning
the server requires a human-authenticated targeted message; use a compatible server or pass
`DISPATCH_AUTH_HEADER`.

### Exit codes

| Code | Meaning |
|------|---------|
| 0 | `PASS:` delivery, correlated reply, and teardown verified; or `SKIP:` server lacks this smoke path. |
| 1 | Any assertion failed — see the `FAIL:` line for which one, plus a captured pane or HTTP status. |

## smoke-role-takeover.sh

It is the only smoke here that needs
neither a model provider nor a deployment, only the tools its prerequisites (below) list, so CI
runs it as five Bazel targets, `//packages/pi-envoy:smoke_role_takeover_<group>`, each a group of
its rows (`--rows`).

### Usage

```bash
bash packages/pi-envoy/scripts/smoke-role-takeover.sh
LEGION_ENVOY_STACK_BIN=<dir> bash packages/pi-envoy/scripts/smoke-role-takeover.sh
bash packages/pi-envoy/scripts/smoke-role-takeover.sh --base-rev 'remote_bookmarks(exact:"main", exact:"origin")'
bash packages/pi-envoy/scripts/smoke-role-takeover.sh --listener-bin <built listener>
bash packages/pi-envoy/scripts/smoke-role-takeover.sh --rows row9_no_instance,row10_live_restart
SMOKE_DROP_ROLE_FROM_COPY=1 bash packages/pi-envoy/scripts/smoke-role-takeover.sh \
  --listener-bin <scratch build that serves the drop route>   # the INFRA-2747 row's control
```

`<dir>` holds `natsd`, `fixturebuckets` and `listener` built from this checkout. Build them in
`packages/envoy`, `natsd` and `fixturebuckets` with the flags of the stamp rule's helper:

```bash
go build -o <dir>/ ./cmd/listener
go build $(scripts/nats-server-stamp.sh) -o <dir>/ ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets
```

Prerequisites, each checked before anything starts: `bash` 5 or later, `bun` with the checkout's
dependencies installed, `curl`, `jq`, `go` when the smoke builds either binary, and `jj`, `git`
and `tar` for `--base-rev`.

### Exit codes

| Code | Meaning |
|------|---------|
| 0 | `SMOKE ROLE TAKEOVER PASS:` every row held. |
| 1 | `SMOKE ROLE TAKEOVER FAIL:` the rows that did not hold are listed, each with the check that failed and what it saw. |
| 2 | Refused: a prerequisite is missing, the configuration is invalid, or a client or service did not start. |
| 129, 130, 143 | Interrupted by SIGHUP, SIGINT or SIGTERM; cleanup still ran. |

## smoke-registration-stall.sh

Manual live smoke for the registration-stall fix (dispatch://INFRA-246): a real headless `omp`
pane against a real Envoy listener, watched through the live registry.

```bash
# against a deployment
ENVOY_URL=<listener> ENVOY_TOKEN_FILE=<0600 file> \
  bash packages/pi-envoy/scripts/smoke-registration-stall.sh --arm recover
# against a listener this run starts itself
bash packages/pi-envoy/scripts/smoke-registration-stall.sh --arm recover --local-stack
```

Exit 0 is `SMOKE <arm> PASS:`, 1 is `SMOKE <arm> FAIL:` naming the observation
that failed, and 2 is a refusal.
