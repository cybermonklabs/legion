# role-publishers-retry.sh

## Publishers and rows

  Runs the daemon's nine role-message flows over eight outbox kinds, the stall teller and the phase reminder against this checkout's listener and a three-server JetStream cluster.
  The conflict notice is a separate `role_message` flow; `conflict_confirm` publishes no message.
  Rows a to e cover a stalled NATS publish and recovery under one key, a sealed stream's `409 stream_refused`, per-publisher 4xx endings and retries, sender-rate refusals, and each no-live-holder state.
  Row d requires five sender-rate refusals followed by one stored copy and one delivery, not a four-refusal stop.
  The former row-c token-check 429 is now row f's `broker-429-recovers`: every 429 is retryable, so it is no longer a final-refusal case.
  Row f runs before row b, whose first case seals the stream for good.
  Each row-b case claims a role its holder already holds since row e's `/release`.
  In daemon row c, a listener JSON error at 400 or 413 ends every flow.
  A capability 403 or denied-forward 403 ends only `notice` and ordinary `role_message`.
  The other seven daemon flows retry those 403s, and all daemon flows retry the row's 401, 405, other 409, 415 and 421.
  Every retry retains the stored row and key; bounded TypeScript publishers keep their final 4xx outcomes.
  Notice capability and denied-forward endings log WARN; ordinary role-message capability logs INFO and denied-forward logs ERROR.
  Each such terminal line follows the successful lease-fenced finish, as does every stream-refusal ERROR.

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

  - `broker-429-recovers`: the control waits out any cached affirmative introspection in real time, then holds the listener's verifier cache and address-bucket clock.
    It exhausts the bucket to its real auth-rate 429 and forwards the publisher's actual request with its credential unchanged while the clock stays held.
    The control requires that forward's `auth_rate_limited` 429 and `Retry-After`, then releases the clock before relaying the original response.
    Release advances the clock by at least `ciphertoken.DefaultAddressLimit.Every` from the held instant and resumes following real time without going backwards.
    The publisher waits no less than the named floor, and its retry presents the same token under the same key.
    No other case can finish or begin while the clock hold is outstanding.
    A missing clock hook or failed hold or release is reported as a scenario setup failure, separately from the publisher's unchanged 429 assertions.

  - `fixed-401-final` and `absent-401-final` keep their shared scenario names.
    The bounded TypeScript publishers end without a trade or resend.
    Every daemon flow instead stays queued and retries under the same key, without a broker trade.
    A controller notice's refused preflight keeps its row pending and publishes nothing.

  - `broker-403-final` uses a valid broker credential and a delivery mode its holder does not advertise.
    The bounded TypeScript publishers end without a resend or another trade.
    The daemon's `notice` ends at WARN and ordinary `role_message` ends at INFO.
    Its other seven flows keep their rows and retry under the same key and token, without another trade.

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
  The runner builds the listener, the route front, `fixturebuckets` and the e2e Go driver and installs the checkout's pinned `nats-server`; `ROLE_PUBLISH_NATS_BIN` may name an already built copy.
  Only this script builds the listener with `-tags role_publishers_auth_clock`, which includes the fixture clock and its hold/release route.
  Ordinary builds pass `Now: nil` to `ciphertoken.New`, keep its `time.Now` default and register no fixture route; no setting, environment variable or flag enables the hook.
  Proof acceptance and the broker's `exp` stay on their existing real clocks in both builds.
  No Docker, model credential, shared NATS server or live sessions database is used.
  The NATS client, route and monitoring ports, the three route fronts (`dev-airlock-stands front`), the fault proxy, the control service and both listener HTTP sockets are kernel-chosen ports bound on loopback.
  All three members must name their routes at start, so each NATS member listens for routes on `127.0.0.1:-1`, reports its port in its log, and has its front, bound first, pointed at that port, while naming all three fronts in `routes`.
  No listener creates a bucket it copies, so once the cluster forms, `fixturebuckets -replicas 3` creates them on it before any listener starts (`fixturebuckets.log`).
  The open listener starts once every member shows the listener's streams with their leaders and three replicas (`listener-streams.txt`): a member that has not yet applied a stream's create answers `stream not found`, which ends a listener's start.
  Session registration retries only the listener's retryable 503 answers, using its normal client pause within one live window or the driver's deadline.
  Each relay holder of a case registers again with the same request every `contracts.SessionHeartbeat`, as a plugin session does, while its case is active: the listener leaves a consumer create that missed its bound to the session's next registration.
  The listener's bearer and the broker account token are random values of the run, each in a file of mode 0600; the bearer reaches the listener as a `--setting` of its start and curl reads its header from a file, so no token is in the repository or in a process's arguments.

  `ROLE_PUBLISH_WORK` names build scratch; `ROLE_PUBLISH_EVIDENCE` names logs and verdicts (default `$ROLE_PUBLISH_WORK/evidence`).
  `ROLE_PUBLISH_GO_LOCK` names the shared Go lock.
  Go compilation and test commands take that lock with `GOGC=20`, `GOMAXPROCS=2`, `-p 1`, `-gcflags='all=-N -l -dwarf=false'` and `-ldflags='-w -s'`.
  Each driver preserves its command's exit status and requires a verdict for every listed case; a build failure, skip or missing case is not a pass.

### Broker-429 delay control

Set `ROLE_PUBLISH_BROKER_429_FORWARD_DELAY=1` for the controlled delayed-forward proof.
It affects only row f's first `broker-429-recovers` publish, across the daemon, teller and both reminders.
After the last exhaustion probe, the control holds that actual publish until two `ciphertoken.DefaultAddressLimit.Every` intervals have passed in real time, the refills a verifier on the real clock would make, or until the test's give-up.
The tagged hook supplies the exported interval; the driver copies no refill duration.
The fixed rig must still give the original first-send assertions a 429 with the same delay enabled.

For the uncontrolled-clock comparison, use a separate immutable source overlay that changes only `brokerTokens.open`'s `Now` back to `nil`, retaining the same hook, driver and delay.
The hook then holds a clock the verifier does not read, reproducing the pre-fix real-time refill.
The original `expectAuthFirstSend` assertion must receive 200 instead of its expected 429.
The control also records the failed auth-rate precondition and relays that actual 200 unchanged.
Do not change assertions, expected outcomes, timeouts or retry counts for either run.

## Auth-only proof and companions

`bash scripts/e2e/role-publishers-retry.sh --auth-only` drives only live row f with the same real listener and cluster.
The control lists and begins no other live row, and the Bun fixture refuses another live row.
Both modes also run the named companion tests: transport invalidation and stale replies, fixed and absent credentials, shared parsing, overlapping reminder replies, HTTP-date/body-only/cut-body waits, cap and expiry, both host restores, and durable outbox ready/restart/rehold/expiry and migration behavior.
These contract tests are not additional live rows.
Normal mode includes row f as well as a to e and the four no-holder product contract tests.
Exit 0 requires every selected live case and companion test to pass.
