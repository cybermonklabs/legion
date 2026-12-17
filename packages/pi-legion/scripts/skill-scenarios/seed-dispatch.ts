// What seed.ts and the scenario seeds (owner-walk-seed.ts, separate-pod-seed.ts, forward-seed.ts)
// share of a run's scratch Dispatch: the person who files a run's issues and answers its asks,
// Dispatch's approval answer, the session of the implementer some of seed.ts's requests are made
// as, the person's approval of a spec, the filing of a world issue, the requests made as the agent
// bearer, and every handoff record of an issue. e2e/api.ts, which this module imports, reads its
// port (DISPATCH_E2E_PORT) when it loads.
import type { Handoff, HandoffSummary } from "@legion/contracts";
import {
  answerAsk,
  baseUrl,
  createIssue,
  e2eAgentToken,
  getArtifact,
  requestApproval,
  withOpenedAsk,
} from "@legion/dispatch-e2e/api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { ProductionDispatch, REQUEST_TIMEOUT_MS } from "./production-dispatch";

/** The person who files the run's issue, posts the source's input and answers every ask. */
export const PERSON = "alice";
/** Dispatch's approval answer (packages/envoy/internal/dispatch/docs/approval_review.go). */
export const APPROVE = "Approve";
/** The implementer's session, never the run's own: tester-proof's implement handoff and its pass
 * are written as it. */
export const IMPLEMENTER = { kind: "session", id: "01a25ca6-71d2-7c7b-954e-75a751f44b08" } as const;

/** How long a seed waits for Dispatch to settle a spec filed with its issue into its first
 * version, which an approval request needs (a request before it is refused `NO_VERSION`), and how
 * often it looks. */
const SPEC_SETTLE_WAIT_MS = 30_000;
const SPEC_SETTLE_POLL_MS = 250;

/** A session a seed writes as: an earlier agent's, never the run's. */
type SeedSession = { kind: "session"; id: string };

/** The person approves the newest version of a spec: an approval request opened as `actor` (the
 * scenario's seeding session; never the run's) once the spec has a settled version, answered
 * Approve as the person. Answers the approved version. */
export async function approveSpec(artifact: string, actor: SeedSession): Promise<number> {
  const deadline = Date.now() + SPEC_SETTLE_WAIT_MS;
  while (((await getArtifact(artifact, { as: "agent" })).versions ?? []).length === 0) {
    if (Date.now() > deadline)
      throw new Error(
        `the spec ${artifact} has no settled version after ${SPEC_SETTLE_WAIT_MS} ms, so nobody can approve it`
      );
    await Bun.sleep(SPEC_SETTLE_POLL_MS);
  }
  const requested = withOpenedAsk(await requestApproval(artifact, {}, { as: "agent", actor }));
  await answerAsk(
    requested.ask.id,
    { selected: [APPROVE], expected_edited_at: requested.ask.edited_at },
    { login: PERSON }
  );
  return requested.version;
}

/** Files one world issue of `project` as the person, with its spec, and the person's approval of
 * that spec, requested as `approver`, where one is given. Answers the issue as a scenario's
 * fixture names it, its status empty until the caller moves it. */
export async function fileWorldIssue<Part extends string>(
  project: string,
  part: Part,
  text: { title: string; spec: string },
  parent: string | null,
  approver: SeedSession | null
) {
  const created = await createIssue(
    { project, force: true, title: text.title, spec: text.spec, parent },
    { login: PERSON }
  );
  const approvedVersion =
    approver === null ? null : await approveSpec(created.primary_artifact_id, approver);
  return {
    key: created.key,
    part,
    title: text.title,
    parent,
    status: "",
    spec: { artifact: created.primary_artifact_id, approvedVersion },
  };
}

/** `GET route` on the run's scratch Dispatch as the agent bearer, its JSON answer; a refusal
 * names the route and Dispatch's answer. */
export function agentGet<T>(route: string): Promise<T> {
  const dispatch = new ProductionDispatch(
    { url: baseUrl, credential: bearerCredential(e2eAgentToken) },
    fetch,
    Bun.sleep
  );
  return dispatch.get(route);
}

/** `POST route` as the agent bearer, with `input` as its JSON body, and Dispatch's JSON answer; a
 * refusal names the route and Dispatch's answer. */
export async function agentPost(route: string, input: unknown): Promise<unknown> {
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
  return response.json();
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
