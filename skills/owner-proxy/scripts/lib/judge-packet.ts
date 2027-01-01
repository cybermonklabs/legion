import { withoutAskBlocks } from "./decision-read-evidence.ts";
import { dispatchGet, readAsk, UnreadableDispatchFact } from "./dispatch-ask.ts";
import {
  type DispatchItem,
  decisionEvidenceCut,
  readDispatchAskAtArrival,
} from "./dispatch-request.ts";
import { field, stringField } from "./json.ts";
import { PersistentJudgeReadFailure } from "./judge-read-failures.ts";

export { dispatchAskTarget, dispatchGet, UnreadableDispatchFact } from "./dispatch-ask.ts";
export {
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  type Revision,
  readDispatchAskAtArrival,
  sameDispatchRevision,
} from "./dispatch-request.ts";

export const DISPATCH_QUESTION_SUBJECT = "Answer the Dispatch question.";

export interface JudgeFacts {
  subject: string;
  evidence: { link: string; text: string }[];
  cannotRead?: string;
  readErrors?: string[];
}

function readOptions(ask: Record<string, unknown>): { label: string; description: string }[] {
  return Array.isArray(ask.options)
    ? ask.options.map((option) => ({
        label: stringField(option, "label"),
        description: stringField(option, "description"),
      }))
    : [];
}

async function readDocument(
  document: DispatchItem["documents"][number],
  scope: string,
  cut: string | undefined,
  get: typeof dispatchGet
) {
  const path = `/api/v1/artifacts/${document.artifact_id}/versions/${document.version}`;
  const value = await get(path, cut);
  const text = field(value, "markdown");
  if (field(value, "number") !== document.version || typeof text !== "string" || !text.trim()) {
    throw new UnreadableDispatchFact(`Cannot read ${document.name} at version ${document.version}`);
  }
  const link = `dispatch://${scope}/artifact/${document.artifact_id}@v${document.version}`;
  return { link, text: withoutAskBlocks(text) };
}

export async function dispatchFacts(
  work: DispatchItem,
  owner: string,
  input:
    | typeof dispatchGet
    | { read?: typeof dispatchGet; ask?: Record<string, unknown> } = dispatchGet
): Promise<JudgeFacts> {
  const { read: get = dispatchGet, ask: savedAsk } =
    typeof input === "function" ? { read: input } : input;
  const cut = decisionEvidenceCut(work);
  const documentCut = work.kind === "questions" ? cut : work.arrived;
  const subject =
    work.kind === "approvals"
      ? `Should every document in the approval request be approved? ${work.documents.map((doc) => doc.name).join(", ")}`
      : DISPATCH_QUESTION_SUBJECT;
  const evidence: JudgeFacts["evidence"] = [];
  try {
    const ownAsk = `/api/v1/asks/${work.id}`;
    const read = savedAsk
      ? (path: string, at?: string) =>
          path === ownAsk ? Promise.resolve({ ask: savedAsk }) : get(path, at)
      : get;
    const { ask, document } = await readAsk(work, read, documentCut, work.arrived);
    const scope = work.issue ?? work.project;
    const link = `dispatch://${scope}${document ? `/artifact/${stringField(document, "slug")}` : ""}`;
    const path = document
      ? `/api/v1/artifacts/${stringField(document, "id")}`
      : `/api/v1/issues/${work.issue}`;
    const documents = [...work.documents];
    if (document && work.kind === "questions") {
      const versions = field(document, "versions");
      const anchor = field(field(ask, "anchor"), "version");
      const current = Array.isArray(versions)
        ? Math.max(0, ...versions.map((version) => Number(field(version, "number")) || 0))
        : 0;
      const version = typeof anchor === "number" ? anchor : current;
      if (!Number.isSafeInteger(version) || version < 1)
        throw new UnreadableDispatchFact(
          "Cannot read the version of the question's project document"
        );
      documents.push({
        artifact_id: stringField(document, "id"),
        name: stringField(document, "name"),
        version,
      });
    } else if (!document) {
      const issue = await get(path, cut);
      if (stringField(issue, "key") !== work.issue)
        throw new UnreadableDispatchFact(`Dispatch returned no matching issue at ${path}`);
      const keys = ["title", "status", "parent", "labels", "primary_artifact_id", "resolved_repo"];
      const fields = Object.fromEntries(keys.map((key) => [key, field(issue, key)]));
      if (Object.values(fields).every((value) => value == null))
        throw new UnreadableDispatchFact(`Dispatch returned no readable issue facts at ${path}`);
      evidence.push({ link, text: JSON.stringify(fields) });
    }
    for (const item of documents) {
      evidence.push(await readDocument(item, scope, documentCut, get));
    }
    const comments = `${path}/comments`;
    const result = await get(comments, cut);
    if (!Array.isArray(result)) {
      throw new UnreadableDispatchFact(
        `Dispatch returned no readable comments list at ${comments}`
      );
    }
    for (const comment of result) {
      if (field(comment, "ask_id") === work.id) continue;
      if (stringField(field(comment, "author"), "id").toLowerCase() !== owner.toLowerCase())
        continue;
      const text = stringField(comment, "body");
      const id = stringField(comment, "id");
      if (id && text) evidence.push({ link: `${link}/comment/${id}`, text });
    }
    return { subject, evidence };
  } catch (error) {
    if (!(error instanceof UnreadableDispatchFact || error instanceof PersistentJudgeReadFailure))
      throw error;
    return {
      subject,
      evidence,
      cannotRead: error.message,
    };
  }
}

export async function dispatchArgumentPacket(
  work: DispatchItem,
  get = dispatchGet
): Promise<{ argument: string; option_labels: readonly string[]; multiple?: boolean }> {
  const ask = await readDispatchAskAtArrival(work, get);
  const question = stringField(ask, "question");
  if (work.kind === "approvals") return { argument: question, option_labels: [] };
  const multiple = ask.multiple === true;
  const options = readOptions(ask);
  const labels = options.map(({ label, description }) =>
    description ? `- ${label}: ${description}` : `- ${label}`
  );
  const selection = options.length
    ? `Offered options (${multiple ? "multiple allowed" : "choose one"})\n${labels.join("\n")}`
    : "";
  return {
    argument: [question, selection].filter(Boolean).join("\n\n"),
    option_labels: options.map(({ label }) => label),
    multiple,
  };
}

export async function dispatchArgument(work: DispatchItem, get = dispatchGet): Promise<string> {
  return (await dispatchArgumentPacket(work, get)).argument;
}
