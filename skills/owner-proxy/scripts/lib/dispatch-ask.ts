import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import { asObject, field, stringField } from "./json.ts";
import {
  requireDispatchReadAnswer,
  UnreadableJudgeFact as UnreadableDispatchFact,
} from "./judge-read-failures.ts";

const ASK_REF =
  /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-(\d+))?(?:\/artifact\/([a-zA-Z0-9._-]+))?\/ask\/([0-9a-f-]{36})$/;
const TIMEOUT_MS = 45_000;
const differentAsk = "Dispatch returned an ask other than the requested item";

export { UnreadableJudgeFact as UnreadableDispatchFact } from "./judge-read-failures.ts";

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

export async function dispatchGet(path: string, cut?: string): Promise<unknown> {
  const suffix = cut ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : "";
  const read = `${path}${suffix}`;
  const response = await captureCommand(["dispatch", "api", "--path", read], {
    timeoutMs: TIMEOUT_MS,
  });
  return requireDispatchReadAnswer(
    read,
    dispatchApiAnswer(response.code, response.stdout, response.stderr)
  );
}

export function matchingAsk(envelope: unknown, id: string, path: string) {
  const ask = asObject(field(envelope, "ask"));
  if (!ask || typeof ask.id !== "string")
    throw new UnreadableDispatchFact(`Dispatch returned no readable ask at ${path}`);
  if (ask.id !== id) throw new UnreadableDispatchFact(`${differentAsk} at ${path}`);
  return ask;
}

export async function readAsk(
  target: DispatchAskTarget,
  get = dispatchGet,
  documentCut?: string,
  askCut?: string
): Promise<{
  ask: Record<string, unknown>;
  document?: Record<string, unknown>;
  envelope: unknown;
}> {
  const path = `/api/v1/asks/${target.id}`;
  const envelope = await get(path, askCut);
  const ask = matchingAsk(envelope, target.id, path);
  if (ask.issue_key === undefined)
    throw new UnreadableDispatchFact(`Dispatch returned no readable ask at ${path}`);
  if (ask.issue_key !== (target.issue ?? null))
    throw new UnreadableDispatchFact(`${differentAsk} at ${path}`);
  if (target.issue) return { ask, envelope };
  const artifact = stringField(ask, "artifact_id");
  if (!/^[0-9a-f-]{36}$/.test(artifact))
    throw new UnreadableDispatchFact(`Dispatch returned no readable artifact binding at ${path}`);
  const artifactPath = `/api/v1/artifacts/${artifact}`;
  const document = asObject(await get(artifactPath, documentCut));
  if (!document || typeof document.id !== "string" || typeof document.project !== "string")
    throw new UnreadableDispatchFact(`Dispatch returned no readable artifact at ${artifactPath}`);
  if (
    document.id !== artifact ||
    document.project !== target.project ||
    document.issue_key !== null ||
    (target.artifact !== artifact && target.artifact !== document.slug)
  ) {
    throw new UnreadableDispatchFact(`${differentAsk} at ${artifactPath}`);
  }
  return { ask, document, envelope };
}
