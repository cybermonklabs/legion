import type { Handoff } from "@legion/contracts";
import type { ApprovalRequestV2, ArtifactUploadV2 } from "@legion/contracts/dispatch-api-v2";
import {
  answerAsk,
  baseUrl,
  createIssue,
  e2eAgentToken,
  userHeaders,
} from "@legion/dispatch-e2e/api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { until } from "@legion/test-fixtures/wait";
import { fetchWithAsks, ProductionDispatch, REQUEST_TIMEOUT_MS } from "./production-dispatch";

export const PERSON = "alice";
export const APPROVE = "Approve";
export const IMPLEMENTER = { kind: "session", id: "01a25ca6-71d2-7c7b-954e-75a751f44b08" } as const;

type SeedSession = { kind: "session"; id: string };

export async function approveSpec(artifact: string, actor: SeedSession): Promise<number> {
  await until(
    `a settled version of the spec ${artifact}, which an approval request needs`,
    async () => (await agentDispatch().artifact(artifact)).version_count > 0
  );
  const { ask, version } = await agentPost<ApprovalRequestV2>(
    `/api/v2/artifacts/${encodeURIComponent(artifact)}/approval-requests`,
    { actor }
  );
  if (ask === null)
    throw new Error(`the approval request on ${artifact} version ${version} opened no ask`);
  await answerAsk(
    ask.id,
    { selected: [APPROVE], expected_edited_at: ask.edited_at },
    { login: PERSON }
  );
  return version;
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

export function agentDispatch(send: typeof fetchWithAsks = fetch): ProductionDispatch {
  return new ProductionDispatch(
    { url: baseUrl, credential: bearerCredential(e2eAgentToken) },
    send,
    Bun.sleep
  );
}

export function agentGet<T>(route: string): Promise<T> {
  return agentDispatch().get(route);
}

export function liveMarkdown(document: string): Promise<string> {
  return agentDispatch(fetchWithAsks).artifactMarkdown(document);
}

async function post<T>(
  route: string,
  headers: Readonly<Record<string, string>>,
  input: object
): Promise<T> {
  const response = await fetch(new URL(route, baseUrl), {
    method: "POST",
    headers: { ...headers, "Content-Type": "application/json" },
    body: JSON.stringify(input),
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
  });
  if (!response.ok)
    throw new Error(`POST ${route} failed: ${response.status} ${await response.text()}`);
  return (await response.json()) as T;
}

export function agentPost<T>(route: string, input: object): Promise<T> {
  return post(route, { Authorization: `Bearer ${e2eAgentToken}` }, input);
}

export async function createIssueDocument(
  issue: string,
  input: { readonly name: string; readonly content: string },
  by: SeedSession | { readonly login: string }
): Promise<ArtifactUploadV2> {
  const route = `/api/v2/issues/${encodeURIComponent(issue)}/artifacts`;
  return "login" in by
    ? post(route, await userHeaders(by.login), input)
    : agentPost(route, { ...input, actor: by });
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
