import { captureCommand } from "./commands.ts";
import { asObject, field, stringField } from "./json.ts";
import { type ApprovalRequestBinding, projectedApprovalRequest } from "./judge-request.ts";

const ASK_REF =
  /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-(\d+))?(?:\/artifact\/([a-zA-Z0-9._-]+))?\/ask\/([0-9a-f-]{36})$/;
const TIMEOUT_MS = 45_000;

export interface DispatchAskTarget {
  project: string;
  id: string;
  issue?: string;
  artifact?: string;
}

export function dispatchAskTarget(ref: string): DispatchAskTarget {
  const [, project, issueNumber, artifact, id] = ASK_REF.exec(ref) ?? [];
  if (!project || !id || (!issueNumber && !artifact)) {
    throw new Error("Use a Dispatch ask reference for an approval request or question");
  }
  return {
    project,
    id,
    ...(issueNumber ? { issue: `${project}-${issueNumber}` } : {}),
    ...(artifact ? { artifact } : {}),
  };
}

export function dispatchItemRoot(item: Pick<DispatchAskTarget, "issue" | "project" | "artifact">): {
  link: string;
  path: string;
} {
  return item.issue
    ? { link: `dispatch://${item.issue}`, path: `/api/v1/issues/${item.issue}` }
    : {
        link: `dispatch://${item.project}/artifact/${item.artifact}`,
        path: `/api/v1/artifacts/${item.artifact}`,
      };
}

export async function dispatchGet(path: string, cut?: string): Promise<unknown> {
  const suffix = cut ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : "";
  const response = await captureCommand(["dispatch", "api", "--path", `${path}${suffix}`], {
    timeoutMs: TIMEOUT_MS,
  });
  if (response.code !== 0) throw new Error(`Could not read ${path} with Dispatch`);
  return JSON.parse(response.stdout);
}

export async function readAsk(
  target: DispatchAskTarget,
  get = dispatchGet,
  documentCut?: string,
  askCut?: string
): Promise<{
  ask: Record<string, unknown>;
  document?: Record<string, unknown>;
  approvalRequest?: ApprovalRequestBinding;
}> {
  const envelope = await get(`/api/v1/asks/${target.id}`, askCut);
  const ask = asObject(field(envelope, "ask"));
  const mismatch = "Dispatch returned an ask other than the requested item";
  if (!ask || ask.id !== target.id || ask.issue_key !== (target.issue ?? null)) {
    throw new Error(mismatch);
  }
  const approvalRequest =
    ask.kind === "approval" ? projectedApprovalRequest(envelope, ask.created_at) : undefined;
  const read = { ask, ...(approvalRequest && { approvalRequest }) };
  if (target.issue) return read;
  const artifact = stringField(ask, "artifact_id");
  if (!/^[0-9a-f-]{36}$/.test(artifact)) throw new Error(mismatch);
  const document = asObject(await get(`/api/v1/artifacts/${artifact}`, documentCut));
  if (
    !document ||
    document.id !== artifact ||
    document.project !== target.project ||
    document.issue_key !== null ||
    (target.artifact !== artifact && target.artifact !== document.slug)
  ) {
    throw new Error(mismatch);
  }
  return { ...read, document };
}
