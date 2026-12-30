# Handle one owner-proxy wake

Use this reference in the parent session when it receives `owner-proxy wake <RFC 3339 time>` or an owner's start, stop or status message. Keep the config path in the session brief.

1. **Reload after interruption.** After compaction or restart, read `skill://owner-proxy`, the config, the configured principles or applicable `ARCHITECTURE.md` files, and the open ledger entries before the next act. Use `owner-proxy status` to see pending and in-flight items. An item judge that resumes reloads the same four inputs.

2. **Start on the owner's message.** Claim `owner-proxy-<owner.github>` with `envoy_role_set` if the session launcher did not claim it. Run `bun "$SKILL_DIR/scripts/owner-proxy.ts" start --config <path>` and reply with the status. Keep the role across ordinary wakes and status requests.
   Startup publishes the alert route before sending the first heartbeat.
   After intake accepts the heartbeat, the proxy writes the start marker and asks the alert sink to clear deliberate-stop downtime.
   Ordinary active wakes send the current clear request again after a successful heartbeat. The sink checks the latest lifecycle marker before applying the request.

3. **Read one wake.** Run `bun "$SKILL_DIR/scripts/owner-proxy.ts" wake --config <path>`.
   The standing deployment sends this wake every five minutes.
   A started proxy sends the heartbeat on that wake even when all kinds are off.
   Check `stopped` and `error` before using its work.
   A stopped result ends this wake.
   A source failure is in `sources` and `reports`.

4. **Start or resume the eligible judges.** Use the returned work order. An item with a `slot` is ready to start. Give its complete JSON work row to `bun "$SKILL_DIR/scripts/owner-proxy.ts" judge --config <path> --work-json -`. A `resume` row with `judge_session` continues that session. Keep each in-flight session on its own item. Act recovery and follow-through work use their owning commands and ledger entries.

5. **Route the other work.** A `review` row uses `owner-proxy review` and `owner-proxy report`. A `teach` row uses the learning command. For an `overdue` row, start a fresh worker with `owner-proxy follow --entry <entry_id>`. An `intent` row uses the act command for its kind and phase.

6. **Route a GitHub delivery.** Subscribe to `notifications.github.<org>.*.pr.>` for each organization with live code-owner reviews. For a review request or change of head, pipe `{repository, number, at, action}` for the named pull request into `bun "$SKILL_DIR/scripts/owner-proxy.ts" wake --config <path> --github-event-json -`. Use the returned work in order. Keep the ordinary wake for recovering items without a delivery.

7. **Read owner messages before the next act.** Answer status with `bun "$SKILL_DIR/scripts/owner-proxy.ts" status --config <path>`, including last wake, last read of each source, each kind's mode, grants with expiry, and waiting items. On stop, run `bun "$SKILL_DIR/scripts/owner-proxy.ts" stop --config <path>` and use the returned `pending` rows. A judge without an intent stops. An unsent intent is cancelled. A `sending` or `sent` intent gets read back. Reply with status after the last judge or read-back finishes.
   A deliberate stop records the owner's request before writing the stop marker in Dispatch.
   A scheduled wake retries an unfinished stop and returns no new work.

For a pending `follow_claim` with `action: read_back`, use `owner-proxy follow --entry <entry_id>` after its original worker exits.

To move the ledger, pause scheduled wakes and quiesce its writers, including any outside the parent's config volume. Preserve existing judging and sending records. Change `ledger` in the config, keep the graph `records` destination, and run `bun "$SKILL_DIR/scripts/owner-proxy.ts" switch-ledger --config <path>`. After it returns the new ledger, resume the outstanding work using the existing claim IDs. Read back a sending intent at its source before any further action.
