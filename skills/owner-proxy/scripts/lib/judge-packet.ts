import { approvalArrival } from "./approval-arrival.ts";
import type { Kind } from "./config.ts";
import { type DispatchAskTarget, dispatchAskTarget, dispatchGet, readAsk } from "./dispatch-ask.ts";
import { readDispatchEvidence } from "./dispatch-item-evidence.ts";
import { field, stringField } from "./json.ts";
import { formatTimestampMicros, latestQuestionRequest, requestMicros } from "./judge-request.ts";

export { dispatchAskTarget, dispatchGet } from "./dispatch-ask.ts";

export const DISPATCH_QUESTION_SUBJECT = "Answer the Dispatch question.";

export type Revision = string | number | null | Record<string, unknown>;

export interface DispatchItem extends DispatchAskTarget {
  kind: Extract<Kind, "approvals" | "questions">;
  item: string;
  arrived: string;
  revision: Revision;
  request_seq?: number;
  evidence_at?: string;
  documents: { artifact_id: string; name: string; version: number }[];
}

export interface JudgeFacts {
  subject: string;
  evidence: { link: string; text: string }[];
  cannotRead?: string;
}

export function decisionEvidenceCut(item: Pick<DispatchItem, "arrived" | "evidence_at">): string {
  const arrived = requestMicros(item.arrived);
  const evidence = requestMicros(item.evidence_at ?? item.arrived);
  if (arrived === undefined || evidence === undefined)
    throw new Error("The decision evidence cutoff is unreadable");
  const lastEligible = arrived - 1n;
  return formatTimestampMicros(evidence < lastEligible ? evidence : lastEligible);
}

function listedDocuments(approval: unknown): DispatchItem["documents"] {
  const documents = field(approval, "documents");
  if (!Array.isArray(documents) || documents.length === 0) {
    throw new Error("The approval request names no documents");
  }
  return documents.map((document) => {
    const artifact_id = stringField(document, "artifact_id");
    const name = stringField(document, "name");
    const version = field(document, "version");
    if (
      !/^[0-9a-f-]{36}$/.test(artifact_id) ||
      !name ||
      typeof version !== "number" ||
      !Number.isInteger(version) ||
      version < 1
    ) {
      throw new Error("The approval request has an unreadable document binding");
    }
    return { artifact_id, name, version };
  });
}

export async function readDispatchItem(
  ref: string,
  read = dispatchGet
): Promise<{ item: DispatchItem; ask: Record<string, unknown> }> {
  const target = dispatchAskTarget(ref);
  const { ask, document } = await readAsk(target, read);
  const shared = {
    ...target,
    ...(document ? { artifact: stringField(document, "id") } : {}),
    item: ref,
  };
  if (ask.kind === "question") {
    const created = stringField(ask, "created_at");
    const edited = typeof ask.edited_at === "string" ? ask.edited_at : null;
    const arrived = latestQuestionRequest(created, edited, ask.asked_of_at);
    return {
      item: { ...shared, kind: "questions", arrived, revision: edited, documents: [] },
      ask,
    };
  }
  if (ask.kind !== "approval")
    throw new Error("Dispatch did not return a question or approval request");
  const documents = listedDocuments(ask.approval);
  const revision = {
    documents: documents
      .map(({ artifact_id, version }) => ({ artifact_id, version }))
      .sort((left, right) => left.artifact_id.localeCompare(right.artifact_id)),
  };
  const scope = target.issue ? `/issues/${target.issue}` : `/artifacts/${shared.artifact}`;
  const arrival = await approvalArrival(`/api/v2${scope}/events`, target.id, documents, read);
  return { item: { ...shared, kind: "approvals", ...arrival, revision, documents }, ask };
}

export async function describeDispatchItem(
  item: string,
  read = dispatchGet
): Promise<DispatchItem> {
  return (await readDispatchItem(item, read)).item;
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
  const subject =
    work.kind === "approvals"
      ? `Should every document in the approval request be approved? ${work.documents.map((doc) => doc.name).join(", ")}`
      : DISPATCH_QUESTION_SUBJECT;
  const evidence: JudgeFacts["evidence"] = [];
  try {
    const ask = options?.ask ?? (await readAsk(work, read, work.kind === "approvals" ? work.arrived : evidenceAt)).ask;
    await readDispatchEvidence({ ...work, evidence_at: evidenceAt }, owner, read, evidence, ask);
    return {
      subject,
      evidence,
    };
  } catch (error) {
    return {
      subject,
      evidence,
      cannotRead: error instanceof Error ? error.message : String(error),
    };
  }
}

export async function dispatchArgument(work: DispatchItem, get = dispatchGet): Promise<string> {
  const { ask } = await readAsk(work, get, work.kind === "approvals" ? work.arrived : undefined);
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
