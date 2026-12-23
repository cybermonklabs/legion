// What seed.ts and the scenario seeds (owner-walk-seed.ts, forward-seed.ts) share of a run's
// scratch Dispatch: the person who files a run's issues and answers its asks,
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

export const PERSON = "alice";
export const APPROVE = "Approve";
export const IMPLEMENTER = { kind: "session", id: "01a25ca6-71d2-7c7b-954e-75a751f44b08" } as const;

const SPEC_SETTLE_WAIT_MS = 30_000;
const SPEC_SETTLE_POLL_MS = 250;

type SeedSession = { kind: "session"; id: string };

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

export function agentGet<T>(route: string): Promise<T> {
  const dispatch = new ProductionDispatch(
    { url: baseUrl, credential: bearerCredential(e2eAgentToken) },
    fetch,
    Bun.sleep
  );
  return dispatch.get(route);
}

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

export async function handoffsOf(issue: string): Promise<Handoff[]> {
  const summaries = await agentGet<HandoffSummary[]>(
    `/api/v1/issues/${encodeURIComponent(issue)}/handoffs`
  );
  const records: Handoff[] = [];
  for (const summary of summaries)
    records.push(await agentGet<Handoff>(`/api/v1/handoffs/${encodeURIComponent(summary.id)}`));
  return records;
}
