import { isDeepStrictEqual } from "node:util";
import { approvalArrival } from "./approval-arrival.ts";
import type { Kind } from "./config.ts";
import {
  askPath,
  type DispatchAskTarget,
  dispatchAskTarget,
  dispatchGet,
  readAsk,
  UnreadableDispatchFact,
} from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import { formatTimestampMicros, timestampMicros } from "./timestamp.ts";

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

export function decisionEvidenceCut(item: {
  arrived: string | null;
  observed_at?: string;
  evidence_at?: string;
}): string {
  const arrival = item.arrived ?? item.observed_at;
  const arrived = timestampMicros(arrival);
  const evidence = timestampMicros(item.evidence_at ?? arrival);
  if (arrived === undefined || evidence === undefined)
    throw new Error("The decision evidence cutoff is unreadable");
  const lastEligible = arrived - 1n;
  return formatTimestampMicros(evidence < lastEligible ? evidence : lastEligible);
}

type DispatchRevision = Pick<DispatchItem, "item" | "project" | "revision" | "request_seq"> & {
  kind: string;
  arrived: string | null;
};

export function sameDispatchRevision(expected: DispatchRevision, actual: DispatchItem): boolean {
  const arrival = timestampMicros(expected.arrived);
  return (
    expected.item === actual.item &&
    expected.kind === actual.kind &&
    expected.project === actual.project &&
    isDeepStrictEqual(expected.revision, actual.revision) &&
    arrival !== undefined &&
    arrival === timestampMicros(actual.arrived) &&
    (expected.request_seq === undefined || expected.request_seq === actual.request_seq)
  );
}

function listedDocuments(approval: unknown, historical = false): DispatchItem["documents"] {
  const listed = field(approval, "documents");
  const documents = historical && listed == null ? [approval] : listed;
  if (!Array.isArray(documents) || documents.length === 0) {
    throw new UnreadableDispatchFact("The approval request names no documents");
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
      throw new UnreadableDispatchFact("The approval request has an unreadable document binding");
    }
    return { artifact_id, name, version };
  });
}

function approvalRevision(documents: DispatchItem["documents"]) {
  return {
    documents: documents
      .map(({ artifact_id, version }) => ({ artifact_id, version }))
      .sort((a, b) => a.artifact_id.localeCompare(b.artifact_id)),
  };
}

function questionRevision(ask: Record<string, unknown>) {
  const revision = typeof ask.edited_at === "string" ? ask.edited_at : null;
  let arrived = stringField(ask, "created_at");
  let latest = timestampMicros(arrived);
  if (latest === undefined) throw new UnreadableDispatchFact("The arrival time is unreadable");
  for (const candidate of [revision, ask.asked_of_at]) {
    if (typeof candidate !== "string") continue;
    const at = timestampMicros(candidate);
    if (at === undefined) throw new UnreadableDispatchFact("The arrival time is unreadable");
    if (at >= latest) {
      arrived = candidate;
      latest = at;
    }
  }
  return { revision, arrived };
}

function approvalRequest(
  target: DispatchAskTarget,
  document: unknown,
  documents: DispatchItem["documents"],
  get: typeof dispatchGet,
  cut?: string
) {
  const scope = target.issue
    ? (["issue", target.issue] as const)
    : (["artifact", stringField(document, "id")] as const);
  return approvalArrival(scope, target.id, documents, get, cut);
}

export async function describeDispatchItem(
  item: string,
  get = dispatchGet,
  checkKind?: (kind: DispatchItem["kind"], project: string) => void
): Promise<DispatchItem> {
  const target = dispatchAskTarget(item);
  const { ask, document } = await readAsk(target, get);
  if (ask.kind !== "approval" && ask.kind !== "question")
    throw new UnreadableDispatchFact("Dispatch did not return a question or approval request");
  const kind = ask.kind === "approval" ? "approvals" : "questions";
  checkKind?.(kind, target.project);
  if (kind === "approvals") {
    const documents = listedDocuments(ask.approval);
    const { arrived, request_seq } = await approvalRequest(target, document, documents, get);
    return {
      ...target,
      item,
      kind,
      arrived,
      revision: approvalRevision(documents),
      request_seq,
      documents,
      evidence_at: arrived,
    };
  }
  const { arrived, revision } = questionRevision(ask);
  return {
    ...target,
    item,
    kind,
    arrived,
    revision,
    documents: [],
    evidence_at: ask.state === "answered" ? arrived : undefined,
  };
}

export class UnreadableDispatchWording extends UnreadableDispatchFact {}

export async function readDispatchAskAtArrival(
  work: DispatchItem,
  get = dispatchGet
): Promise<Record<string, unknown>> {
  const documentCut = work.kind === "approvals" ? work.arrived : undefined;
  const { ask, document } = await readAsk(work, get, documentCut, work.arrived);
  let matches = false;
  if (work.kind === "approvals" && ask.kind === "approval" && work.request_seq !== undefined) {
    const documents = listedDocuments(ask.approval, true);
    const revision = approvalRevision(documents);
    if (isDeepStrictEqual(work.revision, revision)) {
      const request = await approvalRequest(work, document, documents, get, work.arrived);
      matches = sameDispatchRevision(work, { ...work, ...request });
    }
  } else if (work.kind === "questions" && ask.kind === "question") {
    matches = sameDispatchRevision(work, { ...work, ...questionRevision(ask) });
  }
  if (!matches)
    throw new UnreadableDispatchFact(
      `The dated Dispatch ask does not bind to the judgement revision at ${askPath(work.id)} as of ${work.arrived}`
    );
  if (!stringField(ask, "question").trim()) {
    const kind = work.kind === "approvals" ? "approval" : "question";
    throw new UnreadableDispatchWording(`The dated Dispatch ${kind} has no readable wording`);
  }
  return ask;
}
