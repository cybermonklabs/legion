// What the seeders share of a run's scratch Dispatch: the person, spec approval, the session of
// the implementer some of seed.ts's requests are made as, the requests made as the agent bearer,
// and handoffs. e2e/api.ts reads its port (DISPATCH_E2E_PORT) when it loads.
import type { Handoff, HandoffSummary } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import {
  answerAsk,
  baseUrl,
  e2eAgentToken,
  getArtifact,
  requestApproval,
  withOpenedAsk,
} from "../../../dispatch/e2e/api";
import type { ForwardScenario } from "./forward-world";
import { ProductionDispatch, REQUEST_TIMEOUT_MS } from "./production-dispatch";

/** The person who files the run's issue, posts the source's input and answers every ask. */
export const PERSON = "alice";
/** Dispatch's approval answer (packages/envoy/internal/dispatch/docs/approval_review.go). */
export const APPROVE = "Approve";
/** The implementer's session, never the run's own: tester-proof's implement handoff and its pass
 * are written as it. */
export const IMPLEMENTER = { kind: "session", id: "rig-implementer" } as const;

/** How long the seed waits for Dispatch to settle a spec filed with its issue into its first
 * version, which an approval request needs (a request before it is refused `NO_VERSION`), and how
 * often it looks. */
const SPEC_SETTLE_WAIT_MS = 30_000;
const SPEC_SETTLE_POLL_MS = 250;

/** Waits for the spec's first version, opens an approval request as the seeder, and answers it
 * as the person. Returns the approved version. */
export async function approveSpec(
  artifact: string,
  scenario: "owner-walk" | ForwardScenario
): Promise<number> {
  const deadline = Date.now() + SPEC_SETTLE_WAIT_MS;
  while (((await getArtifact(artifact, { as: "agent" })).versions ?? []).length === 0) {
    if (Date.now() > deadline)
      throw new Error(
        `the spec ${artifact} has no settled version after ${SPEC_SETTLE_WAIT_MS} ms, so nobody can approve it`
      );
    await Bun.sleep(SPEC_SETTLE_POLL_MS);
  }
  const requested = withOpenedAsk(
    await requestApproval(
      artifact,
      {},
      { as: "agent", actor: { kind: "session", id: `rig-${scenario}-seed` } }
    )
  );
  await answerAsk(
    requested.ask.id,
    { selected: [APPROVE], expected_edited_at: requested.ask.edited_at },
    { login: PERSON }
  );
  return requested.version;
}

/** Read a route on the run's scratch Dispatch as the agent. */
export function agentGet<T>(route: string): Promise<T> {
  const dispatch = new ProductionDispatch(
    { url: baseUrl, credential: bearerCredential(e2eAgentToken) },
    fetch,
    Bun.sleep
  );
  return dispatch.get(route);
}

/** `POST route` as the agent bearer, with `input` as its JSON body; a refusal names the route and
 * Dispatch's answer. */
export async function agentPost(route: string, input: unknown): Promise<void> {
  const response = await fetch(new URL(route, baseUrl), {
    method: "POST",
    headers: {
      Authorization: `Bearer ${e2eAgentToken}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(input),
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
  });
  if (!response.ok)
    throw new Error(`POST ${route} failed: ${response.status} ${await response.text()}`);
}

/** Every handoff record of `issue`, newest first as `GET /api/v1/issues/{key}/handoffs` lists
 * them, each read whole by id (`GET /api/v1/handoffs/{id}`) for its body. */
export async function handoffsOf(issue: string): Promise<Handoff[]> {
  const summaries = await agentGet<HandoffSummary[]>(
    `/api/v1/issues/${encodeURIComponent(issue)}/handoffs`
  );
  const records: Handoff[] = [];
  for (const summary of summaries)
    records.push(await agentGet<Handoff>(`/api/v1/handoffs/${encodeURIComponent(summary.id)}`));
  return records;
}
