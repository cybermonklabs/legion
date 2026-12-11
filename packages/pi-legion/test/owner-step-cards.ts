// The owner-step notices the `legion` tool's tests show a session, and the session context that
// shows them, for `complete_step`, which takes the run it reports from the newest such notice.
import { renderInbound } from "@legion/envoy-client/delivery";
import type { SessionContext } from "@legion/pi-shared/pi-types";

/** An `owner-step` notice of step `place` of task `task`, run `starts`, naming `phase` and `role`,
 * as the session is shown it: the card pi-envoy hands the host for the daemon's publish to the
 * architect's role topic, whose summary is `owner-step on LEGION-208` and whose payload is the
 * notice (`record.Notice`). */
export function ownerStepEntry(
  place: number,
  starts: number,
  phase: string,
  role: string,
  task = "a"
) {
  const content = renderInbound(
    JSON.stringify({
      event_id: `owner-step-${task}-${place}-${starts}`,
      source: "agent",
      source_session: "legion-daemon:OMP",
      source_event_id: `agent.owner-step-${task}-${place}-${starts}`,
      topic: "notifications.role.legion-omp-legion-208-architect",
      dedupe_key: `outbox:${starts}`,
      issued_at: Date.parse("2026-11-29T08:00:00Z"),
      payload_summary: "owner-step on LEGION-208",
      payload: JSON.stringify({
        kind: "owner-step",
        role,
        phase,
        reason: "Do the step.",
        ownerStep: { task, kind: "step", place, starts },
      }),
    }),
    "ses_208"
  ).content;
  return {
    type: "custom_message",
    customType: "envoy-message",
    content,
    display: true,
    timestamp: "2026-11-29T08:00:00.000Z",
  };
}

/** `context` with `entries` as the session's branch and as its entries: the cards it was shown. */
export function contextShown(context: SessionContext, entries: readonly unknown[]): SessionContext {
  return {
    ...context,
    sessionManager: {
      ...context.sessionManager,
      getBranch: () => entries,
      getEntries: () => entries,
    },
  };
}
