# Pi Envoy diagnostic scripts

## smoke-role-takeover.sh

Live proof that a role claim is weighed on the process that holds it: a second process that
resumed a live session's id can neither take, release nor outlast that session's role
(dispatch://INFRA-783), and a soft claim naming a predecessor takes the role only from a
predecessor that is gone or is the claimant's own client instance (dispatch://INFRA-404, R8 and
A5 of its spec); and once a session that holds a role restarts, the role lookup and the session
listing name the same holder (dispatch://INFRA-2747).
It needs neither a model provider nor a deployment, only the tools its prerequisites (below)
list, so CI runs it as a step of the `envoy-session-stall` job.

It builds natsd (`packages/envoy/internal/testnats/cmd/natsd`) and the listener
(`packages/envoy/cmd/listener`) from the checkout, or starts them from the directory
`LEGION_ENVOY_STACK_BIN` names, which the envoy-session-stall job sets, and runs both on loopback
ports of its own, as [`packages/envoy-client/test/envoy-stack.ts`](../../envoy-client/test/envoy-stack.ts)
does, and drives them with real client processes:

- one Bun process per Oh My Pi Envoy extension instance (`role-takeover/omp-client.ts`), each
  loading this checkout's `extensions/envoy.ts` against the stand-in host the package's own suite
  uses — one session manager whose id and branch the driver moves, and a heartbeat the driver
  ticks rather than a timer. One process is one client instance, with one client instance id;
- the real Claude Code channel server (`packages/claude-envoy/bin/envoy-channel.ts`), spawned and
  driven over MCP by `role-takeover/claude-client.ts`, which is also the parent process whose
  handoff file a `/clear` writes, so the server adopts the new session id on its own.

Every client reaches the listener through a recording proxy of its own
(`role-takeover/listener-proxy.ts`), so each request and the listener's answer to it is read from
a log rather than inferred. Each proxy, like natsd and the listener, binds a port the kernel
chooses and reports it, and the smoke reads the port from that report.

`extensions/role-topics.test.ts` drives `omp-client.ts` the same way, as a Bun test against the
stack `envoy-stack.ts` starts with the listener's Slack webhook on: it posts signed, mention-free
Slack events and reads which sessions were shown them (`ENVOY_ROLE_TOPICS`, in the package
README). `{"op":"entries"}` answers the session's branch, the `envoy-role-claim` records among
them, so that test compares the client instance id a claim recorded with the one the listener's
role lookup names. It runs only with `LEGION_E2E_ENVOY_STACK=1`, in the envoy-session-stall job.

`role-takeover/codex-probe.ts` runs `natsprobe` for the Codex probe rows of
[`scripts/e2e/nats-callout-sessions.sh`](../../../scripts/e2e/README.md#nats-callout-sessionssh) in
the environment a Codex plugin server got (its `/proc/<pid>/environ`), presenting the credential
the plugin's own settings resolve there.

The listener runs with windows of its own, because every row turns on whether a claim's holder is
still answering for it: `ENVOY_SESSION_LIVE_WINDOW=10s`, which is how long a claim stands renewed
after its holder's last registration, and `ENVOY_ROLE_CLAIM_REAP_INTERVAL=2s`, so every row is
swept several times. The one claim the reaper frees in the run is the one a hand-back marked:
no registration renews a marked claim, so it goes within one more reap interval of its renewal
lapsing, though the client that handed it back goes on registering that session id.
`ENVOY_SESSION_GONE_HORIZON` keeps its hour-long default all the same, since every unmarked
claim is kept while its holder's session reads short of `gone`, which is what leaves every
other row's holder in its role. The rows still read the listener's own word for each outcome — a claim
granted, a `409`, or the lookup's `404` — which reads the same whether a standing claim lapsed
where it stood or a pass had already removed it, and a row whose claimant must be refused is
decided inside the window, its holder having answered for the claim immediately before. A row
that waits the window out waits for the listener to say so, never for a sleep.

Eighteen rows are driven, and each prints its verdict line as it ends: `PASS: <row> — <evidence>`
or `FAIL: <row> — <the first check that failed>`, so that CI's record of when each line of the
smoke's log was written times each row
([When each shell harness ran its cases](../../../docs/testing.md#when-each-shell-harness-ran-its-cases)).
The run ends with `SMOKE ROLE TAKEOVER PASS:`, or with the rows that did not hold, each as
`did not hold: <row> — <the check that failed>`, and then `SMOKE ROLE TAKEOVER FAIL:`. The rows:

- **row 1**, twice — a claim under the id that holds the role is granted because nobody renewed
  the standing claim inside the live window: an Oh My Pi plugin reload, and a Claude Code channel
  server restart, each under the session id that holds the role.

- **row 2** — an Oh My Pi fork gets its parent's role, because the parent's live entry carries the
  claimant's own client instance id.

- **row 3** — an Oh My Pi move, in one process, to a session whose records name the held role gets
  it, by the same case.

- **row 4** — a Claude Code `/clear` handoff gets the role: the deregistration removes the
  process's own entry, and the claim then finds no live predecessor.

- **INFRA-783**, four rows — a second process that resumed a live session's id is refused the role
  that session holds (`409` naming it, in Oh My Pi and in Claude Code); the Oh My Pi one is then
  granted the role once the holder stops renewing the claim and the window passes; and the
  process that no longer holds the claim hands the role topic back, which frees nothing.

- **row 5**, three rows — a claim naming a predecessor that is live inside another client
  instance is refused `409` naming it, in Oh My Pi (A5 scenario 1), in a move made by that same
  refused process, and in the Claude Code `/clear` handoff (A5 scenario 2). The live predecessor
  is built from two session ids, since a second process claiming under one id is now decided on
  the standing claim rather than on the predecessor it names.

- **A5**, two rows — a refused process stays registered, and after the holder exits the refused
  Oh My Pi process takes the role on its next session event.

- **INFRA-783**, three further rows — an older client's hand-back, which is a release of a
  role's own lane topic under the holder's session id stating no `client_instance_id`, frees
  nothing and marks the claim: the lookup answers `handed_back`, the real Oh My Pi holder reads
  that as a role it does not hold, claims it back at its next heartbeat and takes the lane's
  next message. The same hand-back against an old-build holder, driven by `curl` because a
  current client would take the role straight back, frees the role a live window and up to one
  reap interval later while
  that client is still registering. And a client that states no process at all — the shape every
  claim standing at a deploy is in — keeps its role across three live windows of registrations
  that carry no `client_instance_id`.

- **INFRA-2747**, one row — a session that holds a role restarts: its Oh My Pi process is
  killed, a new one starts under the same session id and is granted the role once the live
  window passes, and within 90 seconds of that process's first registration
  `GET /v1/roles/<role>` and `GET /v1/sessions?include=unresponsive` name the same holder, or
  both name none. The lookup reads the claim record and the listing the listener's copy of the
  role claims, so a copy that lost the claim shows as the holder listed with no role. The
  lookup's holder is read off its `200` and off its `404` (`holder_lapsed`) alike, since a
  holder nothing renews is lapsed ten seconds on and still holds the role, and a reading counts
  only where the lookup answered one of those and the listing `200`. The row prints how long
  after the first registration the two agreed.

### Usage

```bash
bash packages/pi-envoy/scripts/smoke-role-takeover.sh
LEGION_ENVOY_STACK_BIN=<dir> bash packages/pi-envoy/scripts/smoke-role-takeover.sh
bash packages/pi-envoy/scripts/smoke-role-takeover.sh --base-rev main@origin   # every row passes at b601d25b
bash packages/pi-envoy/scripts/smoke-role-takeover.sh --listener-bin <built listener>
SMOKE_DROP_ROLE_FROM_COPY=1 bash packages/pi-envoy/scripts/smoke-role-takeover.sh \
  --listener-bin <scratch build that serves the drop route>   # the INFRA-2747 row's control
```

`<dir>` holds `natsd` and the listener built from this checkout. Build both with
`(cd packages/envoy && go build -o <dir>/ ./internal/testnats/cmd/natsd ./cmd/listener)`, as the
`envoy-session-stall` job does. The smoke checks only that the two files exist and are executable.
If you edit `packages/envoy` after the build, the smoke runs the rows against the older binaries.
The smoke refuses with exit 2 if `LEGION_ENVOY_STACK_BIN` names a relative path or a directory
without both `natsd` and `listener` as executable files.

`--base-rev <rev>` builds only the listener from that revision, leaving every client as it is in
the working copy. Against `main@origin` at `b601d25b` (2026-11-13) none of the eighteen rows
fail. The eleven of seventeen that once failed there were counted in cybermonklabs/legion#2875
(`277768d83e`, 2026-11-07) against the main of that day, which did not yet have the listener rule
those rows drive; main has carried that change since, so `--base-rev main@origin` is no longer a
negative control for them. The INFRA-2747 row passes there too: with nothing taken out of its
copy, that listener's copy names the restarted holder's role as the claim record does, and that
row's negative control is `SMOKE_DROP_ROLE_FROM_COPY=1` against a scratch build, below. It reads
the revision without touching the working copy (`jj --ignore-working-copy log` resolves it,
`git archive` extracts `packages/envoy`), moves no bookmark and writes nothing outside its
scratch.

`--listener-bin <path>` runs that built listener in place of building one, so a control can run a
scratch build; natsd is still built from the checkout, or started from the directory
`LEGION_ENVOY_STACK_BIN` names. A path that is not an executable file is refused with exit 2,
and so is `--listener-bin` beside `--base-rev`, since each chooses the listener.

`SMOKE_DROP_ROLE_FROM_COPY=1` turns the INFRA-2747 row into its own control
(c-live-restart of dispatch://INFRA-2747). Once the restarted process's claim is granted, the row
asks the listener to take the role out of its copy of the role claims
(`POST /debug/role-copy/drop?role=<role>`) and fails, saying so, on any answer that is not a
`2xx`, so a listener without that route never passes the control by doing nothing. It then reads
the listing once and requires that the drop took the role out of it, sends the process no
heartbeat, and requires at the end that the process sent no registration and no claim, so
nothing but the listener's own repair can put the role back in the copy. The comparison starts
once the drop has answered and keeps the same window. Only a scratch build serves the route: a
patch that adds it is applied to a `git archive` of the revision under `$TMPDIR`, built there with
`go build ./cmd/listener`, and passed with `--listener-bin`. The patch is never committed. A
listener that repairs its copy within the window passes the row; one that does not lists the
holder with no role until the window ends, and the row fails naming the two answers it last read.

Prerequisites, each checked before anything starts: `bash` 5 or later, `bun` with the checkout's
dependencies installed, `curl`, `jq`, `go` when the smoke builds either binary, and `jj`, `git`
and `tar` for `--base-rev`.
Everything the run writes — the binaries it builds, the JetStream store, each client's home and
state directory, every proxy's request log — lives in one `mktemp -d` under `$TMPDIR`, which an
exit trap removes after a pass and keeps after anything else. Nothing it starts inherits this
shell's environment (`env -i` plus `PATH` and what the script sets), so an operator's `ENVOY_*`,
`NATS_*` or `DISPATCH_*` variables never reach a client. A local run takes about two minutes, and
about four with `--base-rev`.

### Exit codes

| Code | Meaning |
|------|---------|
| 0 | `SMOKE ROLE TAKEOVER PASS:` every row held. |
| 1 | `SMOKE ROLE TAKEOVER FAIL:` the rows that did not hold are listed, each with the check that failed and what it saw. |
| 2 | Refused: a prerequisite is missing, the configuration is invalid, or a client or service did not start. |
| 129, 130, 143 | Interrupted by SIGHUP, SIGINT or SIGTERM; cleanup still ran. |

## local-stack.sh

The loopback Envoy stack `smoke-role-takeover.sh` brings up, in one sourced file: the natsd and
listener builds (`build_natsd`, `build_listener`, each taking the `packages/envoy` directory to
build from, which is how `smoke-role-takeover.sh --base-rev` builds the listener from another
revision), the argv and assignments each service is run with (`set_natsd_argv`, `set_listener_env`),
when it is up (`natsd_serving`, `listener_healthy`, polled with `poll_until`) and the ports it
reports it bound (`natsd_port`, `listener_addr`). Each service binds port 0 and names the port the
kernel gave it: no port is picked free and handed to a service, since another process can take
such a port before the service binds it. It is sourced, never run: it starts no process, so every
script keeps its own isolation, logs, traps, timeouts, messages and exit codes.
`packages/envoy-client/test/envoy-stack.ts` is the same stack for the TypeScript suite.

## listener-api.sh

The listener's own HTTP surface, in the second sourced file `smoke-role-takeover.sh` brings in
beside `local-stack.sh`: one raw call either way (`listener_get`, `listener_post`), the three
requests a client built before dispatch://INFRA-783 sends, which that smoke drives by `curl`
because no client in the checkout can be made to send them (`old_register`, `old_claim`,
`old_handback`), and the readers every row states its outcome in — one field of
`GET /v1/roles/<role>` (`role_field`, and `role_holder`, `role_instance`, `role_handed_back`,
`role_reason`, `role_unrenewed` over it) and the registry's answer for a session (`registered`,
`unregistered`). It is sourced, never run, and reads three variables the caller sets:
`envoy_url`, `work` and `curl_max_time`.

## role-takeover/clients.sh

The clients themselves, in the third sourced file `smoke-role-takeover.sh` brings in, beside the
Bun drivers it starts: a recording proxy and a process per client (`start_proxy`, `start_omp`,
`start_claude`), the stdin and stdout one command is sent and answered over (`client_fifo`,
`client_ready`, `send`), the readers of each client's proxy log — the claims it made
(`claim_status`, `claim_holder`, `first_claim_status`, `first_claim_holder`, `made_claim`,
`claim_count`), the registrations it sent (`instance_id`, `registered_at`,
`first_registered_at`), the requests of either kind (`claim_writes`), its deregistration
(`delete_answer`) and its hand-backs (`release_status`, `release_instance`, `released`) — and the
two ways a row makes a holder answer for its claim (`renew_omp`, `renew_claude`). It is sourced,
never run: it starts no process of its own, and it reads the scratch directory, the driver
directory, the checkout, the listener and natsd URLs, the Oh My Pi client's windows, the two
client timeouts and the run id that the smoke sets.

## skill-scenarios/rig.sh

Replays skill scenarios on real agents, to compare two versions of a skill. Each label is one
checkout's packed plugin in an isolated Oh My Pi home (`rig.sh profile <label> <checkout>`); each
run is one fresh `omp -p` agent given one task a skill rule governs, scored afterwards from what the
stand-ins and the scratch Dispatch recorded (`rig.sh score`). `rig.sh live-read <label> <skill>...`
has one session read every file of a skill and reports whether each arrived whole.

```bash
cd packages/pi-legion/scripts/skill-scenarios
LEGION_E2E_MODEL_GATEWAY_URL=<gateway>/anthropic ./rig.sh profile head <checkout>
# or, with no gateway: LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file>
# or, through a provider block of your own models.yml whose apiKey is `!cat <absolute file>`:
#   LEGION_E2E_MODEL_ROUTE=provider LEGION_E2E_MODEL_PROVIDER_FILE=<models.yml> LEGION_E2E_MODEL_PROVIDER=<block>
#   a block named after a built-in provider holds that provider's whole catalog under its key, and a listed model that
#   takes the block's baseUrl narrows it to that model's api: give each openai-responses model its own baseUrl, or
#   OpenAI's other models keep its host
./rig.sh batch ask-on-message 5 head base   # starts and stops Postgres, NATS, the listener, and each run's own scratch Dispatch
./rig.sh batch tester-proof 5 head base
./rig.sh score
```

The spec-writing and spec-rewrite scenarios measure how an agent writes a Dispatch spec:

```bash
bun fetch-spec-sources.ts --out "$SKILL_SCENARIOS_WORK/sources" <issue key | dispatch://PROJECT/artifact/slug>
SKILL_SCENARIOS_SUPERPOWERS=<superpowers plugin> ./rig.sh profile main <checkout>
SKILL_SCENARIOS_SOURCE=<directory under sources/> ./rig.sh batch spec-writing 1 main
./rig.sh judge "$SKILL_SCENARIOS_WORK"/runs/spec-writing-main-1
./rig.sh score spec-writing
```

The scenarios and every input are in the script's header (`./rig.sh` with no arguments prints it),
and each scenario's scoring rule is on the `score.ts` function that scores it. It needs a model
route (the gateway, an Anthropic key file, or a provider block of the operator's own models.yml).
A batch also needs Docker, unless both `SKILL_SCENARIOS_POSTGRES_URL` and
`SKILL_SCENARIOS_NATS_URL` are set: the batch then uses those two servers, starts no container,
and needs `psql` and `python3` instead, to read the Postgres URL with libpq and to reach the
server. `SKILL_SCENARIOS_POSTGRES_URL` must be a `postgres://` or `postgresql://` URL of the
Postgres on this machine.
A judge always runs in a Docker container. Every container a batch or a judge starts has CPU and
memory limits.
`SKILL_SCENARIOS_WORK` must have no `.omp` in it or above it, so not under your home directory: Oh
My Pi would load that directory's plugins and not the label's. Its bounded waits, port picks and
process stops are
[`scripts/e2e/lib/rig.sh`](../../../scripts/e2e/README.md#librigsh)'s. Nothing a batch runs reaches
production Dispatch, GitHub, Envoy or NATS: it starts nothing with the caller's `DISPATCH_*`,
`ENVOY_*` or `NATS_*` variables, and `seed.ts` refuses to run while `PLAYWRIGHT_BASE_URL` or
`E2E_AGENT_TOKEN` is set. For NATS this holds only when the batch starts its own NATS, or when
`SKILL_SCENARIOS_NATS_URL` names a scratch server of the batch's own: the listener and every
tester-proof run's agent get that URL. That is the environment only: an agent reads the whole
filesystem, the other label's checkout included, so `score.ts` does not score a run that read
outside its own label. A judge is held tighter: `rig.sh judge-omp` runs each one in a Docker
container that sees only its own directory, read-only but for its one answer file and its
transcript, so a judge cannot read the run's transcript or another judge's input. On the key-file
route the container reads the key file itself. On the gateway route the gateway's key command runs
on the host, once for each judge, because it needs the operator's home and session bus. The
container gets only the token, from an owner-only file that is removed when the judge ends. On the
provider route the profile's models.yml is the block as the operator wrote it, `!cat` command
included, so no key is copied anywhere: the container mounts the directory of the file that
command reads, read-only.

Two tools read production Dispatch, with GET requests only, as the calling session does (its
envoy.json, or `DISPATCH_URL` with a token): `fetch-spec-sources.ts`, which writes a source's input
into the work directory for the spec scenarios, and `label-comments.ts`, which labels the comments
people wrote in a window and prints the share that complain about writing. Neither writes inside a
checkout. Text either one reads from production stays in the work directory and is never committed.
