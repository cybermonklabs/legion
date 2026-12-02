// What seed.ts and owner-walk-seed.ts share of a run's scratch Dispatch: the person who files a
// run's issues and answers its asks, Dispatch's approval answer, the session of the implementer
// some of seed.ts's requests are made as, and every handoff record of an issue. e2e/api.ts, which
// this module imports, reads its port (DISPATCH_E2E_PORT) when it loads.
import { type HandoffWithBody, listHandoffs } from "../../../dispatch/e2e/api";

/** The person who files the run's issue, posts the source's input and answers every ask. */
export const PERSON = "alice";
/** Dispatch's approval answer (packages/envoy/internal/dispatch/docs/approval_review.go). */
export const APPROVE = "Approve";
/** The implementer's session, never the run's own: tester-proof's implement handoff and its pass
 * are written as it. */
export const IMPLEMENTER = { kind: "session", id: "rig-implementer" } as const;

/** Every handoff record of `issue`, newest first as `GET /api/v2/issues/{key}/handoffs` lists
 * them, each with its body (`include=body`), read as the agent bearer. */
export function handoffsOf(issue: string): Promise<HandoffWithBody[]> {
  return listHandoffs(issue, { as: "agent" });
}
