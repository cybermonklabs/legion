import { captureCommand } from "./commands.ts";
import type { Kind } from "./config.ts";
import { asObject, field, stringField } from "./json.ts";

const ASK_REF =
  /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)(?:\/artifact\/[a-zA-Z0-9._-]+)?\/ask\/([0-9a-f-]{36})$/;
const TIMEOUT_MS = 45_000;
const FRAME =
  /(?:^|\n|(?<=\.)\s)(?:\*\*)?(?:recommendation|recommended option|my recommendation|my preference|rationale|why i recommend)\b/i;

export type Revision = string | number | null | Record<string, unknown>;

export interface DispatchItem {
  kind: Extract<Kind, "approvals" | "questions">;
  item: string;
  issue: string;
  project: string;
  id: string;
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

export function dispatchAskTarget(ref: string): { issue: string; id: string } {
  const [, issue, id] = ASK_REF.exec(ref) ?? [];
  if (!issue || !id)
    throw new Error("Use a Dispatch ask reference for an approval request or question");
  return { issue, id };
}

export async function dispatchGet(path: string, cut?: string): Promise<unknown> {
  const suffix = cut ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : "";
  const response = await captureCommand(["dispatch", "api", "--path", `${path}${suffix}`], {
    timeoutMs: TIMEOUT_MS,
  });
  if (response.code !== 0) throw new Error(`Could not read ${path} with Dispatch`);
  return JSON.parse(response.stdout);
}

async function readAsk(target: { issue: string; id: string }): Promise<Record<string, unknown>> {
  const envelope = await dispatchGet(`/api/v1/asks/${target.id}`);
  const ask = asObject(field(envelope, "ask"));
  if (!ask || ask.id !== target.id || ask.issue_key !== target.issue) {
    throw new Error("Dispatch returned an ask other than the requested item");
  }
  return ask;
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

export async function describeDispatchItem(item: string): Promise<DispatchItem> {
  const target = dispatchAskTarget(item);
  const ask = await readAsk(target);
  const arrived = stringField(ask, "created_at");
  if (Number.isNaN(Date.parse(arrived))) throw new Error("The arrival time is unreadable");
  const edited = typeof ask.edited_at === "string" ? ask.edited_at : null;
  const evidence_at = ask.state === "answered" ? (edited ?? arrived) : undefined;
  const project = target.issue.slice(0, target.issue.indexOf("-"));
  if (ask.kind === "question") {
    return {
      ...target,
      item,
      kind: "questions",
      project,
      arrived,
      revision: edited,
      documents: [],
      evidence_at,
    };
  }
  if (ask.kind !== "approval")
    throw new Error("Dispatch did not return a question or approval request");
  const documents = listedDocuments(ask.approval);
  const revision = {
    documents: documents
      .map(({ artifact_id, version }) => ({ artifact_id, version }))
      .sort((a, b) => a.artifact_id.localeCompare(b.artifact_id)),
  };
  return { ...target, item, kind: "approvals", project, arrived, revision, documents, evidence_at };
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

async function readDocument(
  document: DispatchItem["documents"][number],
  issue: string,
  cut?: string
) {
  const path = `/api/v1/artifacts/${document.artifact_id}/versions/${document.version}`;
  const value = await dispatchGet(path, cut);
  const text = field(value, "markdown");
  if (field(value, "number") !== document.version || typeof text !== "string" || !text.trim()) {
    throw new Error(`Cannot read ${document.name} at version ${document.version}`);
  }
  const link = `dispatch://${issue}/artifact/${document.artifact_id}@v${document.version}`;
  return { link, text: text.replace(/^(:{3,})(?:ask|decision)\b[^\n]*\n[\s\S]*?^\1\s*$/gm, "") };
}

export async function dispatchFacts(work: DispatchItem, owner: string): Promise<JudgeFacts> {
  const ask = await readAsk(work);
  const subject =
    work.kind === "approvals"
      ? `Should every document in the approval request be approved? ${work.documents.map((doc) => doc.name).join(", ")}`
      : statement(stringField(ask, "question")).subject;
  const evidence: JudgeFacts["evidence"] = [];
  try {
    const issue = await dispatchGet(`/api/v1/issues/${work.issue}`, work.evidence_at);
    const fields = Object.fromEntries(
      ["title", "status", "parent", "labels", "primary_artifact_id", "resolved_repo"].map((key) => [
        key,
        field(issue, key),
      ])
    );
    evidence.push({ link: `dispatch://${work.issue}`, text: JSON.stringify(fields) });
    for (const document of work.documents) {
      evidence.push(await readDocument(document, work.issue, work.evidence_at));
    }
    const result = await dispatchGet(`/api/v1/issues/${work.issue}/comments`, work.evidence_at);
    if (Array.isArray(result)) {
      for (const comment of result) {
        if (field(comment, "ask_id") === work.id) continue;
        if (stringField(field(comment, "author"), "id").toLowerCase() !== owner.toLowerCase())
          continue;
        const text = stringField(comment, "body");
        const id = stringField(comment, "id");
        if (id && text) evidence.push({ link: `dispatch://${work.issue}/comment/${id}`, text });
      }
    }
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
  const ask = await readAsk(work);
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
