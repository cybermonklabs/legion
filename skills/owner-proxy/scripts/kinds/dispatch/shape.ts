import { latestQuestionRequest, projectedApprovalRequest } from "../../lib/judge-request.ts";
import type { JsonValue, SourceItem, SourceScope } from "../registry.ts";

export type WireKind = "approval" | "question";

export function scopedAskQuery(scope: SourceScope, kind: WireKind, inbox = false): URLSearchParams {
  const query = new URLSearchParams({ assignee: "me", kind: kind === "question" ? "ask" : kind });
  if (inbox) query.set("waiting_on", "human");
  for (const project of scope.projects ?? []) query.append("project", project);
  for (const project of scope.excludeProjects ?? []) query.append("exclude_project", project);
  return query;
}

export function inProjectScope(scope: SourceScope, project: string): boolean {
  return (scope.projects?.includes(project) ?? true) && !scope.excludeProjects?.includes(project);
}

export function object(value: unknown): Record<string, unknown> | undefined {
  if (typeof value === "object" && value !== null && !Array.isArray(value)) {
    return value as Record<string, unknown>;
  }
}

export function text(value: unknown): string | undefined {
  if (typeof value === "string" && value.length > 0) return value;
}

export function timestamp(value: unknown, field: string): string {
  const result = text(value);
  if (!result || !Number.isFinite(Date.parse(result))) {
    throw new Error(`Dispatch returned an invalid ${field}`);
  }
  return result;
}

function documentKeys(row: Record<string, unknown> | undefined): unknown[] {
  return [row?.artifact_id, row?.slug, row?.name];
}

function approvalRevision(
  approval: Record<string, unknown> | undefined,
  keys: unknown[],
  versionField: "version" | "requested_version"
): JsonValue {
  const documents = approval?.documents ?? [approval];
  if (!Array.isArray(documents) || documents.length === 0) {
    throw new Error("Dispatch approval has no document versions");
  }
  const revision = documents.map((value) => {
    const document = object(value);
    const artifactId = text(document?.artifact_id);
    const version = document?.[versionField];
    if (
      !artifactId ||
      typeof version !== "number" ||
      !Number.isSafeInteger(version) ||
      version <= 0
    ) {
      throw new Error("Dispatch approval has an invalid document version");
    }
    keys.push(...documentKeys(document));
    return { artifact_id: artifactId, version };
  });
  return { documents: revision.sort((a, b) => a.artifact_id.localeCompare(b.artifact_id)) };
}

export function askItem(value: unknown, kind: WireKind, waitingList = false): SourceItem {
  const row = object(value);
  const id = text(row?.id);
  if (!row || !id || row.kind !== kind) throw new Error(`Dispatch returned an invalid ${kind} ask`);

  const issue = text(row.issue_key) ?? text(object(row.issue)?.key);
  const document = object(row.document);
  const project = text(row.project) ?? text(document?.project) ?? issue?.split("-", 1)[0];
  const approval = object(row.approval);
  const artifactId = text(row.artifact_id) ?? text(approval?.artifact_id);
  if (!project || (!issue && !artifactId))
    throw new Error(`Dispatch ask ${id} has no owner reference`);
  const item = issue
    ? `dispatch://${issue}/ask/${id}`
    : `dispatch://${project}/artifact/${artifactId}/ask/${id}`;

  const keys: unknown[] = [
    project,
    issue,
    artifactId,
    row.artifact_slug,
    row.artifact_name,
    ...documentKeys(document),
    ...documentKeys(object(row.anchor_artifact)),
    ...documentKeys(object(row.block_artifact)),
    ...documentKeys(object(row.approval_artifact)),
  ];
  const revision =
    kind === "approval"
      ? approvalRevision(approval, keys, waitingList ? "requested_version" : "version")
      : row.edited_at == null
        ? null
        : timestamp(row.edited_at, "ask edited_at");
  const arrived = timestamp(row.created_at, "ask arrival");
  const request =
    kind === "approval" && !waitingList ? projectedApprovalRequest(row, arrived) : undefined;
  return {
    item,
    project,
    revision,
    arrived,
    ...(request && { revision_arrived: request.arrived, request_seq: request.request_seq }),
    ...(kind === "question" && {
      revision_arrived: latestQuestionRequest(arrived, row.edited_at, row.asked_of_at),
    }),
    keys: [
      ...new Set(keys.filter((key): key is string => typeof key === "string" && key.length > 0)),
    ],
  };
}
