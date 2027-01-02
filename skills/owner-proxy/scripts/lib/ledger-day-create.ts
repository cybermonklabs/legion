import {
  captureCommand,
  captureDispatchLedgerCreate,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchCreateKey,
  Unreadable,
} from "./commands.ts";
import { pendingDispatchCreates, recoverDispatchCreate } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused, matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import { field, listField, stringField } from "./json.ts";
import {
  type CommandText,
  type RecordDocument,
  readRecordDocument,
  recordName,
  recordSlug,
} from "./record-doc.ts";
import { dispatchCreateStore } from "./run-report-file.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

export type DayCreateResult =
  | CommandText
  | { status: "confirmed" }
  | { status: "uncertain"; detail: string };

export class DispatchLedgerCreateUnknown extends Error {
  override name = "DispatchLedgerCreateUnknown";

  constructor(
    readonly key: string,
    readonly target: string,
    readonly committed = false
  ) {
    super(
      committed
        ? `Dispatch committed the create for ${target} without a matching receipt`
        : `The Dispatch create for ${target} could not be confirmed`
    );
  }
}

export const ledgerCommandTimeoutMs = 30_000;

export const dispatchLedgerGet: DispatchGet = async (path) => {
  const result = await captureCommand(["dispatch", "api", "--path", path], {
    timeoutMs: ledgerCommandTimeoutMs,
  });
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
};

function createPath(project: string): string {
  return `/api/v1/projects/${project}/artifacts`;
}

function dayCreateKey(project: string, day: string): string {
  return dispatchCreateKey("ledger-day", project, day);
}

function dayCreateProblem(project: string, day: string, committed: boolean) {
  return new DispatchLedgerCreateUnknown(
    dayCreateKey(project, day),
    `dispatch://${project}/artifact/${recordSlug(day)}`,
    committed
  );
}

export function dayOfDocument(name: string): string | undefined {
  return /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/.exec(name)?.[1];
}

export function dayHeading(day: string): string {
  return `# Owner proxy record ${day}\n`;
}

export async function readCanonicalProjectDay(
  get: DispatchGet,
  project: string,
  day: string,
  ref: string
): Promise<RecordDocument | null> {
  const doc = await readRecordDocument(get, project, recordSlug(day), ref);
  if (!doc) return null;
  const heading = doc.markdown.split(/\r?\n/, 1)[0];
  if (!doc.token || heading !== dayHeading(day).trimEnd())
    throw new Unreadable(`${ref} answered no canonical project-day document`);
  return doc;
}

async function readProjectDayReceipt(project: string, day: string, session: string) {
  try {
    const doc = await readCanonicalProjectDay(
      dispatchLedgerGet,
      project,
      day,
      `dispatch://${project}/artifact/${recordSlug(day)}`
    );
    if (!doc) return "";
    if (!doc.artifactId) return null;
    const response = await dispatchLedgerGet(
      `/api/v1/artifacts/${encodeURIComponent(doc.artifactId)}/versions/1`
    );
    const authors = listField(response.body, "authors");
    return response.status === 200 &&
      field(response.body, "number") === 1 &&
      stringField(response.body, "markdown").trimEnd() === dayHeading(day).trimEnd() &&
      authors.length === 1 &&
      matchesDispatchCreateActor(authors[0], session)
      ? doc.artifactId
      : null;
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    checkWakeDeadline();
    return null;
  }
}

export async function createProjectDay(
  project: string,
  name: string,
  content: string
): Promise<DayCreateResult> {
  const day = dayOfDocument(name);
  if (!/^[A-Z][A-Z0-9]*$/.test(project) || !day || content !== dayHeading(day)) {
    throw new Error("Unknown Dispatch ledger document create");
  }
  const path = createPath(project);
  const key = dayCreateKey(project, day);
  const result = await recoverDispatchCreate(
    path,
    key,
    { name, content },
    {
      readReceipt: ({ actor }) => readProjectDayReceipt(project, day, actor.id),
      post: (attempt) =>
        captureDispatchLedgerCreate(project, name, content, attempt.key, attempt.actor, {
          timeoutMs: ledgerCommandTimeoutMs,
          beforeSpawn: attempt.beforeSpawn,
        }),
    },
    dispatchCreateStore
  );
  if (result.status === "unknown") throw dayCreateProblem(project, day, result.committed);
  if (result.status === "pending") return { status: "uncertain", detail: result.detail };
  return { status: "confirmed" };
}

export async function* unconfirmedProjectDayCreates(ref: string) {
  const project = /^dispatch:\/\/([A-Z][A-Z0-9]*)$/.exec(ref)?.[1];
  if (!project) return;
  const path = createPath(project);
  for (const attempt of await pendingDispatchCreates(path, dispatchCreateStore)) {
    checkWakeDeadline();
    if (attempt.firstPostAt > Date.now()) continue;
    const day = dayOfDocument(stringField(attempt.body, "name"));
    if (
      !day ||
      attempt.body.content !== dayHeading(day) ||
      attempt.logicalKey !== dayCreateKey(project, day)
    ) {
      continue;
    }
    const result = await recoverDispatchCreate(
      path,
      attempt.logicalKey,
      { name: recordName(day), content: dayHeading(day) },
      { readReceipt: ({ actor }) => readProjectDayReceipt(project, day, actor.id) },
      dispatchCreateStore
    ).catch((error: unknown) => {
      if (!(error instanceof DispatchCreateRefused)) throw error;
    });
    if (result?.status === "unknown") yield dayCreateProblem(project, day, result.committed);
  }
}
