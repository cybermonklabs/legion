# role-publishers-retry.sh

## Publishers and rows

  Runs the daemon's ten role-message flows over nine outbox kinds, the stall teller and the phase reminder against this checkout's listener and a three-server JetStream cluster.
  The conflict notice is a separate `role_message` flow; `conflict_confirm` publishes no message.
  Rows a to e cover a stalled NATS publish and recovery under one key, a sealed stream's `409 stream_refused`, reachable final 4xx answers, sender-rate refusals, and each no-live-holder state.
  Row d requires five sender-rate refusals followed by one stored copy and one delivery, not a four-refusal stop.
  The former row-c token-check 429 is now row f's `broker-429-recovers`: every 429 is retryable, so it is no longer a final-refusal case.
  Row f runs before row b, whose first case seals the stream for good.
  Each row-b case claims a role its holder already holds since row e's `/release`.

  Row f uses the production constructors and credentials:
  the daemon's `settleCredentials`, `listenerCredentialOf` and listener publisher;
  Oh My Pi's `createStallPublisher` and `createNoticePublisher` with `createPhaseReminder`;
  and Claude Code's `createChannelEnvoyClient` and `createPhaseHookEndpoint`, as wired by the channel server.
  The TypeScript factories receive settings from the real `sessionEnvoySettings` loader, which selects the real `brokerCredential`, a fixed bearer or no credential.
  The control service also stands in for the secrets broker: it trades pod identities for tokens bound to the callers' actual keys and serves the listener's introspection requests.
  The listener's `ENVOY_PUBLIC_URL` is the control URL, which each request's actual proof names.
  The gateway forwards row-f Authorization and DPoP headers unchanged.
  Headers, tokens, proof keys and broker responses stay private; evidence contains only presentation-equality booleans and trade lifecycle facts, never credential fingerprints.
  `producer-binaries.sha256` identifies the listener and control binaries actually run; the external Job records their immutable checkout and overlay inputs.

  - `broker-401-recovers`: the broker ends the token before the publisher's first attempt.
    The real listener answers `401 BROKER_TOKEN_NOT_ACTIVE`, the credential drops that presentation, and the owning publisher retries under the same key with a newly traded token.
    The daemon's controller notice reads its role first, so its lookup meets the refusal before its publish, which then presents the replacement token.

  - `broker-429-recovers`: the control exhausts the listener's introspection bucket immediately before forwarding the first publish.
    A cached affirmative introspection is allowed to expire first; the daemon's preflight can have populated it.
    The listener answers `429` with `Retry-After`, the publisher waits no less than that floor, and its retry presents the same token under the same key.

  - `fixed-401-final` and `absent-401-final`: the listener's plain 401 ends a publish without a trade or resend.
    A controller notice's refused preflight keeps its row pending and publishes nothing, as that flow already specifies.

  - `broker-403-final`: a request for a delivery mode its holder does not advertise reaches the listener under a valid broker credential and is refused with 403, without a resend or another trade.

  Request faults and NATS state changes make the real listener write the answers; the gateway forwards responses without replacing them.
  The daemon names no source session and is not sender-rate limited.
  The teller and reminder receive `202 kept`, not 404, for an unheld role; its next holder receives the kept copy once through its durable consumer.
  Four named product contract tests cover the no-holder 404 this live listener does not give those publishers.

## Running the proof

  Run `bash scripts/e2e/role-publishers-retry.sh` in a builds Job with a PostgreSQL 18 pgvector sidecar, never in an issue pod.
  Set `LEGION_TEST_PG_DSN` to that disposable loopback test server, with permission to create and drop databases, and `TMPDIR` to the Job's scratch volume.
  The run without `--auth-only` needs a listener that answers a sealed stream's `409 stream_refused`, which row b's `sealed-stream` case requires (`packages/daemon/internal/daemon/role_publishers_live_test.go`).
  Where this checkout's listener (`packages/envoy/cmd/listener`) does not give that answer, run `bash scripts/e2e/role-publishers-retry.sh --auth-only` instead, as [Auth-only proof and companions](#auth-only-proof-and-companions) says.
  Needs `go`, `bun`, `jj`, `curl`, `jq`, `flock`, `python3`, GNU coreutils and download access for Go and Bun dependencies.
  The rig refuses to start without `jj`, since the companion rows of `packages/pi-legion`'s `extensions/legion.test.ts` it runs skip without it.
  The runner builds the listener, the route front and the e2e Go driver and installs the checkout's pinned `nats-server`; `ROLE_PUBLISH_NATS_BIN` may name an already built copy.
  No Docker, model credential, shared NATS server or live sessions database is used.
  The NATS client, route and monitoring ports, the three route fronts (`dev-airlock-stands front`), the fault proxy, the control service and both listener HTTP sockets are kernel-chosen ports bound on loopback.
  All three members must name their routes at start, so each NATS member listens for routes on `127.0.0.1:-1`, reports its port in its log, and has its front, bound first, pointed at that port, while naming all three fronts in `routes`.
  The open listener starts once every member shows the listener's streams with their leaders and three replicas (`listener-streams.txt`).
  Session registration retries only the listener's retryable 503 answers, using its normal client pause within one live window or the driver's deadline.

  `ROLE_PUBLISH_WORK` names build scratch; `ROLE_PUBLISH_EVIDENCE` names logs and verdicts (default `$ROLE_PUBLISH_WORK/evidence`).
  `ROLE_PUBLISH_GO_LOCK` names the shared Go lock.
  Go compilation and test commands take that lock with `GOGC=20`, `GOMAXPROCS=2`, `-p 1`, `-gcflags='all=-N -l -dwarf=false'` and `-ldflags='-w -s'`.
  `load.log` records a sample every 2 s plus each row's start and end: NATS API/consumer/message counters and response times, process CPU/RSS, and node/cgroup load.
  Load samples decide no verdict.
  Each driver preserves its command's exit status and requires a verdict for every listed case; a build failure, skip or missing case is not a pass.

## Auth-only proof and companions

`bash scripts/e2e/role-publishers-retry.sh --auth-only` drives only live row f with the same real listener and cluster.
The control lists and begins no other live row, and the Bun fixture refuses another live row.
Both modes also run the named companion tests: transport invalidation and stale replies, fixed and absent credentials, shared parsing, overlapping reminder replies, HTTP-date/body-only/cut-body waits, cap and expiry, both host restores, and durable outbox ready/restart/rehold/expiry and migration behavior.
These contract tests are not additional live rows.
Normal mode includes row f as well as a to e and the four no-holder product contract tests.
Exit 0 requires every selected live case and companion test to pass.
