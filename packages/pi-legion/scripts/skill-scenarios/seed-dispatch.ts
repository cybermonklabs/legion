import type { Handoff } from "@legion/contracts";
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
import { testCall } from "@legion/test-fixtures/test-call";
import { until } from "@legion/test-fixtures/wait";
import { ProductionDispatch, REQUEST_TIMEOUT_MS } from "./production-dispatch";

export const PERSON = "alice";
export const APPROVE = "Approve";
export const IMPLEMENTER = { kind: "session", id: "01a25ca6-71d2-7c7b-954e-75a751f44b08" } as const;

type SeedSession = { kind: "session"; id: string };

export async function approveSpec(artifact: string, actor: SeedSession): Promise<number> {
  await until(
    `a settled version of the spec ${artifact}, which an approval request needs`,
    async () => ((await getArtifact(artifact, { as: "agent" })).versions ?? []).length > 0
  );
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
    (url, init) =>
      fetch(url, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init.headers)), ...testCall },
      }),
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
      ...testCall,
    },
    body: JSON.stringify(input),
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
  });
  if (!response.ok)
    throw new Error(`POST ${route} failed: ${response.status} ${await response.text()}`);
}

export async function handoffsOf(issue: string): Promise<Handoff[]> {
  const records: Handoff[] = [];
  for (;;) {
    const { items, total } = await agentGet<{ items: Handoff[]; total: number }>(
      `/api/v2/issues/${encodeURIComponent(issue)}/handoffs?include=body&limit=20&offset=${records.length}`
    );
    records.push(...items);
    if (items.length === 0 || records.length >= total) return records;
  }
}
