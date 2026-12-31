import { captureCommand, dispatchApiAnswer, dispatchCreateKey } from "./commands.ts";
import { withDispatchCreateLock } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused, matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import { postFailure, savedFailurePost } from "./failure-delivery.ts";
import type { ReportAttempt, ReportConfig } from "./failure-report.ts";
import { asObject, field, listField, stringField } from "./json.ts";
import { assertFailureReportDestination, REPORT_ISSUE } from "./report-destination.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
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

async function readDocument(path: string, allowMissing = false): Promise<unknown> {
  const read = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  const answer = dispatchApiAnswer(read.code, read.stdout, read.stderr);
  if (allowMissing && answer.status === 404) return undefined;
  if (answer.status !== 200)
    throw new Error(`The full-list document read returned HTTP ${answer.status}`);
  return answer.body;
}

async function ensureReportDocument(
  destination: string,
  document: ReportDocumentPart
): Promise<void> {
  assertFailureReportDestination(destination);
  const issue = REPORT_ISSUE.exec(destination)?.[1];
  if (!issue) throw new Error("A full-list document requires a Dispatch issue");
  const { key, name, slug, content } = document;
  const path = `/api/v1/issues/${issue}/artifacts`;
  async function readReceipt(_saved: Record<string, unknown>, session: string) {
    const artifact = await readDocument(`${path}/${encodeURIComponent(slug)}`, true);
    if (artifact === undefined) return "";
    const id = stringField(artifact, "id");
    if (
      !id ||
      field(artifact, "issue_key") !== issue ||
      field(artifact, "kind") !== "doc" ||
      field(artifact, "slug") !== slug ||
      field(artifact, "name") !== name
    ) {
      throw new Error(
        `Dispatch has no matching full-list document at ${destination}/artifact/${slug}`
      );
    }
    const version = await readDocument(
      `/api/v1/artifacts/${encodeURIComponent(id)}/versions/${REPORT_DOCUMENT_VERSION}`
    );
    const authors = listField(version, "authors");
    if (
      field(version, "number") !== REPORT_DOCUMENT_VERSION ||
      field(version, "markdown") !== content ||
      authors.length !== 1 ||
      !matchesDispatchCreateActor(authors[0], session)
    ) {
      throw new Error(`Dispatch has no matching first version of the full-list document ${id}`);
    }
    return id;
  }
  await withDispatchCreateLock(path, key, async () => {
    const { attempt, outcome, receipt } = await postFailure(
      path,
      key,
      { name, content },
      () => "",
      readReceipt
    );
    if (receipt || attempt.confirmed) return;
    if (outcome?.status === "in_flight")
      throw new Error("Dispatch is still creating the full-list document");
    if (!attempt.started && !(await attempt.hasPost()))
      throw new Error("The full-list document create did not start");
    if (!(await readReceipt(attempt.body, attempt.actor.id)))
      throw new Error(
        `Dispatch has no matching full-list document at ${destination}/artifact/${slug}`
      );
    await attempt.recordConfirmed();
  });
}

export async function deliverReportDocument(
  config: ReportConfig,
  destination: string,
  document: ReportDocument,
  noticeKey: string,
  at: string
): Promise<Pick<ReportAttempt, "errors" | "pending" | "refusalCode"> | undefined> {
  try {
    for (const part of document.parts ?? []) await ensureReportDocument(destination, part);
    await ensureReportDocument(destination, document);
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
