import { approvalArrival } from "./approval-arrival.ts";
import type { Kind } from "./config.ts";
import { withoutAskBlocks } from "./decision-read-evidence.ts";
import { type DispatchAskTarget, dispatchAskTarget, dispatchGet, readAsk } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";

export { dispatchAskTarget, dispatchGet } from "./dispatch-ask.ts";

export const DISPATCH_QUESTION_SUBJECT = "Answer the Dispatch question.";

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
}

export function decisionEvidenceCut(item: Pick<DispatchItem, "arrived" | "evidence_at">): string {
  const arrived = Date.parse(item.arrived);
  return new Date(
    Math.min(arrived - 1, Date.parse(item.evidence_at ?? item.arrived))
  ).toISOString();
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

export async function describeDispatchItem(item: string, get = dispatchGet): Promise<DispatchItem> {
  const target = dispatchAskTarget(item);
  const { ask, document } = await readAsk(target, get);
  if (ask.kind === "approval") {
    const documents = listedDocuments(ask.approval);
    const revision = {
      documents: documents
        .map(({ artifact_id, version }) => ({ artifact_id, version }))
        .sort((a, b) => a.artifact_id.localeCompare(b.artifact_id)),
    };
    const scope = target.issue
      ? `/issues/${target.issue}`
      : `/artifacts/${stringField(document, "id")}`;
    const arrived = await approvalArrival(`/api/v2${scope}/events`, target.id, documents, get);
    return {
      ...target,
      item,
      kind: "approvals",
      arrived,
      revision,
      documents,
      evidence_at: arrived,
    };
  }
  if (ask.kind !== "question")
    throw new Error("Dispatch did not return a question or approval request");
  const created = stringField(ask, "created_at");
  if (Number.isNaN(Date.parse(created))) throw new Error("The arrival time is unreadable");
  const edited = typeof ask.edited_at === "string" ? ask.edited_at : null;
  const arrived = [edited, ask.asked_of_at].reduce<string>(
    (latest, time) =>
      typeof time === "string" && Date.parse(time) > Date.parse(latest) ? time : latest,
    created
  );
  return {
    ...target,
    item,
    kind: "questions",
    arrived,
    revision: edited,
    documents: [],
    evidence_at: ask.state === "answered" ? arrived : undefined,
  };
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
    throw new Error(`Cannot read ${document.name} at version ${document.version}`);
  }
  const link = `dispatch://${scope}/artifact/${document.artifact_id}@v${document.version}`;
  return { link, text: withoutAskBlocks(text) };
}

export async function dispatchFacts(
  work: DispatchItem,
  owner: string,
  get = dispatchGet
): Promise<JudgeFacts> {
  const cut = decisionEvidenceCut(work);
  const documentCut = work.kind === "questions" ? cut : work.evidence_at;
  const subject =
    work.kind === "approvals"
      ? `Should every document in the approval request be approved? ${work.documents.map((doc) => doc.name).join(", ")}`
      : DISPATCH_QUESTION_SUBJECT;
  const evidence: JudgeFacts["evidence"] = [];
  try {
    const { ask, document } = await readAsk(work, get, documentCut);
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
        throw new Error("Cannot read the version of the question's project document");
      documents.push({
        artifact_id: stringField(document, "id"),
        name: stringField(document, "name"),
        version,
      });
    } else if (!document) {
      const issue = await get(path, cut);
      const keys = ["title", "status", "parent", "labels", "primary_artifact_id", "resolved_repo"];
      const fields = Object.fromEntries(keys.map((key) => [key, field(issue, key)]));
      evidence.push({ link, text: JSON.stringify(fields) });
    }
    for (const item of documents) {
      evidence.push(await readDocument(item, scope, documentCut, get));
    }
    const result = await get(`${path}/comments`, cut);
    if (Array.isArray(result)) {
      for (const comment of result) {
        if (field(comment, "ask_id") === work.id) continue;
        if (stringField(field(comment, "author"), "id").toLowerCase() !== owner.toLowerCase())
          continue;
        const text = stringField(comment, "body");
        const id = stringField(comment, "id");
        if (id && text) evidence.push({ link: `${link}/comment/${id}`, text });
      }
    }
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
  const { ask } = await readAsk(
    work,
    get,
    work.kind === "questions" ? undefined : work.evidence_at
  );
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
