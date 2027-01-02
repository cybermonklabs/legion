import { existsSync } from "node:fs";
import {
  captureCommand,
  dispatchApiAnswer,
  dispatchCreateKey,
  dispatchKeyedRuntime,
  Unreadable,
} from "./commands.ts";
import { credentialFor } from "./config-credentials.ts";
import {
  type DispatchCreateAttempt,
  priorReportArtifactAttempts,
} from "./dispatch-create-attempt.ts";
import {
  isFinalArtifactUploadPath,
  readDispatchCreatePaths,
  replacementDispatchCreateKey,
  savedDispatchCreateResumeKey,
} from "./dispatch-create-journal.ts";
import { DispatchCreateRefused, matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import {
  brokerDispatchArtifactPost,
  readDispatchArtifactLogin,
} from "./dispatch-keyed-artifact.ts";
import { verifyDispatchProxySession } from "./dispatch-keyed-post.ts";
import { failureCreateRoute, recoverFailureCreate, savedFailurePost } from "./failure-delivery.ts";
import type { ReportAttempt, ReportConfig } from "./failure-report.ts";
import { asObject, field, listField, stringField } from "./json.ts";
import { artifactCreateBody, readArtifactBySlug } from "./record-doc.ts";
import { assertFailureReportDestination, REPORT_ISSUE } from "./report-destination.ts";
import { reportUnknownDispatchCreate } from "./report-unknown-create.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
import { dispatchCreateStore } from "./run-report-file.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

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

async function reportArtifactTransport(config: ReportConfig, previousPaths: readonly string[]) {
  const credentials = config.credentials;
  const secret = credentials && credentialFor({ credentials }, "dispatch", "write");
  const origin = process.env.DISPATCH_URL?.trim();
  if (!secret || !origin || !credentials) {
    throw new Error("Dispatch report upload requires its configured write credential and origin");
  }
  const sessionOptions = { runtime: dispatchKeyedRuntime, timeoutMs: 30_000 };
  const options = {
    ...sessionOptions,
    origin,
    secret,
    expectedOwner: config.owner.email,
    grantTtlMs: credentials.grant_ttl,
    reason: "Write an owner proxy failure report document.",
    legacyPaths: previousPaths,
  };
  const login = await readDispatchArtifactLogin(options);
  const upload = brokerDispatchArtifactPost(options);
  return {
    login,
    verifySession: (session: string) => verifyDispatchProxySession(sessionOptions, session),
    post: (attempt: DispatchCreateAttempt) =>
      upload({
        path: attempt.endpoint,
        key: attempt.key,
        body: { ...attempt.body, actor: attempt.actor },
        login: attempt.login,
        beforeSpawn: attempt.beforeSpawn,
      }),
  };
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
  const route = await failureCreateRoute(issue, key, "artifacts");
  const body = artifactCreateBody(name, content);
  const result = await recoverFailureCreate(
    route,
    key,
    body,
    {
      reconcileOnly: retired,
      cutover: {
        previousPaths: route.previousPaths,
        finalBody: (attempt) => ({ ...attempt.body, ...body }),
      },
      async readReceipt({ body, actor }) {
        let artifact: Record<string, unknown> | null;
        try {
          artifact = await readArtifactBySlug(readDocument, { issue }, slug, destination);
        } catch (error) {
          if (!(error instanceof Unreadable)) throw error;
          checkWakeDeadline();
          return null;
        }
        if (!artifact) return "";
        const id = stringField(artifact, "id");
        if (artifact.name !== body.name) return null;
        const version = await readDocument(
          `/api/v2/artifacts/${encodeURIComponent(id)}/versions/${REPORT_DOCUMENT_VERSION}`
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
    () => reportArtifactTransport(config, route.previousPaths)
  );
  const target = `${destination}/artifact/${slug}`;
  if (result.status === "unknown" && (retired || result.committed)) {
    await reportUnknownDispatchCreate(config, {
      key,
      target,
      committed: result.committed,
      destination: retired ? config.report_to : destination,
    });
  }
  if (!retired && "detail" in result) throw new Error(`${target}: ${result.detail}`);
}

async function priorFinalReportArtifacts(currentIssue: string, entryName: string) {
  const journal = `${dispatchCreateStore.reportPath()}.dispatch-creates.jsonl`;
  if (!existsSync(journal)) return [];
  const origin = process.env.DISPATCH_URL ?? "";
  const partsPrefix = `${entryName.slice(0, -".md".length)}-`;
  return dispatchCreateStore.withFile(
    true,
    async (file) => {
      const records = [];
      for (const [path, attempts] of await readDispatchCreatePaths(
        file,
        origin,
        dispatchCreateStore
      )) {
        if (!isFinalArtifactUploadPath(path)) continue;
        const issue = new URLSearchParams(path.split("?", 2)[1]).get("issue");
        if (!issue || issue === currentIssue) continue;
        const replacementKeys = new Set(
          [...attempts.keys()].map((key) => replacementDispatchCreateKey(path, key))
        );
        for (const key of attempts.keys()) {
          if (replacementKeys.has(key)) continue;
          const active = attempts.get(savedDispatchCreateResumeKey(path, key, attempts));
          if (
            active?.firstPostAt === undefined ||
            active.refusal ||
            active.confirmed ||
            active.handoffTo ||
            active.supersededBy
          )
            continue;
          const { name, content } = active.request?.body ?? {};
          if (
            typeof name === "string" &&
            typeof content === "string" &&
            (name === entryName ||
              (name.startsWith(partsPrefix) &&
                /^(part|index)-\d+\.md$/.test(name.slice(partsPrefix.length))))
          ) {
            records.push({ issue, key, name, content });
          }
        }
      }
      return records;
    },
    journal
  );
}

export async function reconcilePriorReportDocuments(
  config: ReportConfig,
  destination: string,
  entryName: string
): Promise<void> {
  const issue = REPORT_ISSUE.exec(destination)?.[1];
  if (!issue) throw new Error("A full-list document requires a Dispatch issue");
  const legacy = await priorReportArtifactAttempts(issue, entryName, dispatchCreateStore);
  const final = await priorFinalReportArtifacts(issue, entryName);
  for (const { issue: previous, key, name, content } of [...legacy, ...final]) {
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
