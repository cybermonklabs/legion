import type { Kind } from "./config.ts";
import { type DispatchAskTarget, dispatchAskTarget, dispatchGet, readAsk } from "./dispatch-ask.ts";
import { readDispatchEvidence } from "./dispatch-item-evidence.ts";
import { field, stringField } from "./json.ts";

export { dispatchAskTarget, dispatchGet } from "./dispatch-ask.ts";

const FRAME =
  /(?:^|\n|(?<=\.)\s)(?:\*\*)?(?:recommendation|recommended option|my recommendation|my preference|rationale|why i recommend)\b/i;

export type Revision = string | number | null | Record<string, unknown>;

export interface DispatchItem extends DispatchAskTarget {
  kind: Extract<Kind, "approvals" | "questions">;
  item: string;
  arrived: string;
  revision: Revision;
  evidence_at?: string;
  documents: { artifact_id: string; name: string; version: number }[];
}

export interface JudgeFacts {
  subject: string;
  evidence: { link: string; text: string }[];
  cannotRead?: string;
  options?: string[];
  multiple?: boolean;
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
  const arrived = stringField(ask, "created_at");
  if (Number.isNaN(Date.parse(arrived))) throw new Error("The arrival time is unreadable");
  const edited = typeof ask.edited_at === "string" ? ask.edited_at : null;
  const evidence_at = ask.state === "answered" ? (edited ?? arrived) : undefined;
  const shared = {
    ...target,
    ...(document ? { artifact: stringField(document, "id") } : {}),
    item: ref,
    arrived,
    evidence_at,
  };
  if (ask.kind === "question") {
    return { item: { ...shared, kind: "questions", revision: edited, documents: [] }, ask };
  }
  if (ask.kind !== "approval")
    throw new Error("Dispatch did not return a question or approval request");
  const documents = listedDocuments(ask.approval);
  const revision = {
    documents: documents
      .map(({ artifact_id, version }) => ({ artifact_id, version }))
      .sort((left, right) => left.artifact_id.localeCompare(right.artifact_id)),
  };
  return { item: { ...shared, kind: "approvals", revision, documents }, ask };
}

export async function describeDispatchItem(
  item: string,
  read = dispatchGet
): Promise<DispatchItem> {
  return (await readDispatchItem(item, read)).item;
}

function statement(question: string): { subject: string; argument: string } {
  const boundary = question.search(FRAME);
  return boundary < 0
    ? { subject: question.trim(), argument: "" }
    : { subject: question.slice(0, boundary).trim(), argument: question.slice(boundary).trim() };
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
  input?:
    | typeof dispatchGet
    | { read?: typeof dispatchGet; ask?: Record<string, unknown>; comments?: unknown[] }
): Promise<JudgeFacts> {
  const options = typeof input === "function" ? { read: input } : input;
  const read = options?.read ?? dispatchGet;
  const ask = options?.ask ?? (await readAsk(work, read, work.evidence_at)).ask;
  const subject =
    work.kind === "approvals"
      ? `Should every document in the approval request be approved? ${work.documents.map((doc) => doc.name).join(", ")}`
      : statement(stringField(ask, "question")).subject;
  const evidence: JudgeFacts["evidence"] = [];
  try {
    await readDispatchEvidence(work, owner, read, evidence, ask, options?.comments);
    return {
      subject,
      evidence,
      options: readOptions(ask).map((option) => option.label),
      multiple: ask.multiple === true,
    };
  } catch (error) {
    return {
      subject,
      evidence,
      cannotRead: error instanceof Error ? error.message : String(error),
    };
  }
}

export async function dispatchArgument(work: DispatchItem): Promise<string> {
  const { ask } = await readAsk(work);
  if (work.kind === "approvals") return stringField(ask, "question");
  return [
    statement(stringField(ask, "question")).argument,
    ...readOptions(ask)
      .filter(({ description }) => description)
      .map(({ label, description }) => `${label}: ${description}`),
  ]
    .filter(Boolean)
    .join("\n\n");
}
