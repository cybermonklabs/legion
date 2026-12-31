import { dispatchGet, readAsk } from "./dispatch-ask.ts";
import { readDispatchEvidence } from "./dispatch-item-evidence.ts";
import {
  type DispatchItem,
  decisionEvidenceCut,
  readDispatchAskAtArrival,
} from "./dispatch-request.ts";
import { stringField } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";

export { dispatchAskTarget, dispatchGet } from "./dispatch-ask.ts";
export {
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  type Revision,
  readDispatchAskAtArrival,
  sameDispatchRevision,
} from "./dispatch-request.ts";
export { UnreadableJudgeFact } from "./judge-read-failures.ts";

export const DISPATCH_QUESTION_SUBJECT = "Answer the Dispatch question.";

export interface JudgeFacts {
  subject: string;
  evidence: { link: string; text: string }[];
  cannotRead?: string;
}

function readOptions(ask: Record<string, unknown>): { label: string; description: string }[] {
  return Array.isArray(ask.options)
    ? ask.options.map((option) => ({
        label: stringField(option, "label"),
        description: stringField(option, "description"),
      }))
    : [];
}

export async function dispatchFacts(
  work: DispatchItem,
  owner: string,
  input?: typeof dispatchGet | { read?: typeof dispatchGet; ask?: Record<string, unknown> }
): Promise<JudgeFacts> {
  const options = typeof input === "function" ? { read: input } : input;
  const read = options?.read ?? dispatchGet;
  const evidenceAt = decisionEvidenceCut(work);
  const documentCut = work.kind === "approvals" ? work.arrived : evidenceAt;
  const subject =
    work.kind === "approvals"
      ? `Should every document in the approval request be approved? ${work.documents.map((doc) => doc.name).join(", ")}`
      : DISPATCH_QUESTION_SUBJECT;
  const evidence: JudgeFacts["evidence"] = [];
  try {
    const ask = options?.ask ?? (await readAsk(work, read, documentCut, work.arrived)).ask;
    await readDispatchEvidence({ ...work, evidence_at: evidenceAt }, owner, read, evidence, ask);
    return { subject, evidence };
  } catch (error) {
    if (!(error instanceof UnreadableJudgeFact)) throw error;
    return { subject, evidence: [], cannotRead: error.message };
  }
}

export async function dispatchArgument(work: DispatchItem, get = dispatchGet): Promise<string> {
  const ask = await readDispatchAskAtArrival(work, get);
  const question = stringField(ask, "question");
  if (work.kind === "approvals") return question;
  const options = readOptions(ask);
  if (options.length === 0) return question;
  const labels = options.map(({ label, description }) =>
    description ? `- ${label}: ${description}` : `- ${label}`
  );
  return [
    question,
    `Offered options (${ask.multiple === true ? "multiple allowed" : "choose one"})\n${labels.join("\n")}`,
  ]
    .filter(Boolean)
    .join("\n\n");
}
