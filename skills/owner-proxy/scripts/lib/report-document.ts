import { captureCommand, dispatchApiAnswer, dispatchCreateKey } from "./commands.ts";
import { priorReportArtifactAttempts, recoverDispatchCreate } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused, matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import { postReportCreate, savedFailurePost } from "./failure-delivery.ts";
import type { ReportAttempt, ReportConfig } from "./failure-report.ts";
import { asObject, field, listField, stringField } from "./json.ts";
import { assertFailureReportDestination, REPORT_ISSUE } from "./report-destination.ts";
import { reportUnknownDispatchCreate } from "./report-unknown-create.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
import { dispatchCreateStore } from "./run-report-file.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export const REPORT_DOCUMENT_VERSION = 1;

export interface ReportDocumentPart {
  key: string;
  slug: string;
  name: string;
  content: string;
}

export interface ReportDocument extends ReportDocumentPart {
  parts?: readonly ReportDocumentPart[];
}

function isReportDocumentPart(input: unknown): input is ReportDocumentPart {
  const document = asObject(input);
  return (
    !!document &&
    typeof document.key === "string" &&
    typeof document.name === "string" &&
    typeof document.slug === "string" &&
    typeof document.content === "string"
  );
}

export function isReportDocument(input: unknown): input is ReportDocument {
  const document = asObject(input);
  return (
    isReportDocumentPart(document) &&
    (document.parts === undefined ||
      (Array.isArray(document.parts) && document.parts.every(isReportDocumentPart)))
  );
}

export async function hasStartedReportDocument(destination: string, document: ReportDocument) {
  const first = document.parts?.[0] ?? document;
  return (await savedFailurePost(destination, first.key, "artifacts")) !== undefined;
}

async function readDocument(path: string) {
  const read = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  return dispatchApiAnswer(read.code, read.stdout, read.stderr);
}

async function ensureReportDocument(
  config: ReportConfig,
  destination: string,
  document: ReportDocumentPart,
  retired = false
): Promise<void> {
  assertFailureReportDestination(destination);
  const issue = REPORT_ISSUE.exec(destination)?.[1];
  if (!issue) throw new Error("A full-list document requires a Dispatch issue");
  const { key, name, slug, content } = document;
  const path = `/api/v1/issues/${issue}/artifacts`;
  const result = await recoverDispatchCreate(
    path,
    key,
    { name, content },
    {
      reconcileOnly: retired,
      post: (attempt) => postReportCreate(path, attempt),
      async readReceipt({ body, actor }) {
        const artifact = await readDocument(`${path}/${encodeURIComponent(slug)}`);
        if (
          artifact.status === 404 &&
          stringField(artifact.body, "error").startsWith("ARTIFACT_NOT_FOUND:")
        ) {
          return "";
        }
        const id = stringField(artifact.body, "id");
        if (
          artifact.status !== 200 ||
          !id ||
          field(artifact.body, "issue_key") !== issue ||
          field(artifact.body, "kind") !== "doc" ||
          field(artifact.body, "slug") !== slug ||
          field(artifact.body, "name") !== body.name
        ) {
          return null;
        }
        const version = await readDocument(
          `/api/v1/artifacts/${encodeURIComponent(id)}/versions/${REPORT_DOCUMENT_VERSION}`
        );
        const authors = listField(version.body, "authors");
        if (
          version.status !== 200 ||
          field(version.body, "number") !== REPORT_DOCUMENT_VERSION ||
          field(version.body, "markdown") !== body.content ||
          authors.length !== 1 ||
          !matchesDispatchCreateActor(authors[0], actor.id)
        ) {
          return null;
        }
        return id;
      },
    },
    dispatchCreateStore
  );
  const target = `${destination}/artifact/${slug}`;
  if (result.status === "unknown") {
    await reportUnknownDispatchCreate(config, {
      key,
      target,
      committed: result.committed,
      destination: retired ? config.report_to : destination,
    });
  }
  if (!retired && "detail" in result) throw new Error(`${target}: ${result.detail}`);
}

export async function reconcilePriorReportDocuments(
  config: ReportConfig,
  destination: string,
  entryName: string
): Promise<void> {
  const issue = REPORT_ISSUE.exec(destination)?.[1];
  if (!issue) throw new Error("A full-list document requires a Dispatch issue");
  for (const { issue: previous, key, name, content } of await priorReportArtifactAttempts(
    issue,
    entryName,
    dispatchCreateStore
  )) {
    try {
      await ensureReportDocument(
        config,
        `dispatch://${previous}`,
        { key, name, content, slug: name.replace(/\.md$/, "-md") },
        true
      );
    } catch (error) {
      if (!(error instanceof DispatchCreateRefused)) throw error;
    }
  }
}

export async function deliverReportDocument(
  config: ReportConfig,
  destination: string,
  document: ReportDocument,
  noticeKey: string,
  at: string
): Promise<Pick<ReportAttempt, "errors" | "pending" | "refusalCode"> | undefined> {
  try {
    for (const part of document.parts ?? []) await ensureReportDocument(config, destination, part);
    await ensureReportDocument(config, destination, document);
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    const errors = [`Full-list document delivery failed: ${error}`];
    if (error instanceof DispatchCreateRefused) {
      try {
        const queued = await queueFailureForWake(config, {
          type: "report_full_list_refused",
          key: dispatchCreateKey("r13-full-list-refused", document.key),
          at,
          message: `Dispatch refused the full list for notice ${noticeKey} (${error.code}). The full list is saved in the owner proxy report journal.`,
        });
        if (queued) return { errors, pending: [], refusalCode: error.code };
      } catch (queueError) {
        if (queueError instanceof WakeDeadlineExceeded) throw queueError;
        errors.push(`Could not queue the full-list refusal notice: ${queueError}`);
      }
    }
    return { errors, pending: ["owner"] };
  }
}
