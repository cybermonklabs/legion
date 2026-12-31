import {
  captureCommand,
  captureDispatchLedgerCreate,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchCreateKey,
} from "./commands.ts";
import {
  dispatchCreateAttempt,
  pendingDispatchCreates,
  withDispatchCreateLock,
} from "./dispatch-create-attempt.ts";
import {
  type DispatchCreateOutcome,
  decodeDispatchCreateOutcome,
  matchesDispatchCreateActor,
} from "./dispatch-create-outcome.ts";
import { field, listField, stringField } from "./json.ts";
import {
  type CommandText,
  type RecordDocument,
  readRecordDocument,
  recordName,
  recordSlug,
} from "./record-doc.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

type DayCreateOutcome =
  | DispatchCreateOutcome
  | { status: "expired"; key: string }
  | { status: "confirmed" };

export type DayCreateResult =
  | CommandText
  | (DayCreateOutcome & { confirm(): Promise<void>; writingSession: string });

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
        : `The Dispatch create for ${target} could not be confirmed before its replay window expired`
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

export function dayCreateProblem(project: string, day: string, committed: boolean) {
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
) {
  const doc = await readRecordDocument(get, project, recordSlug(day), ref);
  const heading = doc?.markdown.split(/\r?\n/, 1)[0];
  return doc?.token && heading === dayHeading(day).trimEnd() ? doc : null;
}

export async function hasProjectDayCreateReceipt(
  get: DispatchGet,
  doc: RecordDocument,
  day: string,
  session: string
): Promise<boolean> {
  if (!doc.artifactId) return false;
  const response = await get(`/api/v1/artifacts/${encodeURIComponent(doc.artifactId)}/versions/1`);
  const authors = listField(response.body, "authors");
  return (
    response.status === 200 &&
    field(response.body, "number") === 1 &&
    stringField(response.body, "markdown").trimEnd() === dayHeading(day).trimEnd() &&
    authors.length === 1 &&
    matchesDispatchCreateActor(authors[0], session)
  );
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
  return withDispatchCreateLock(path, key, async () => {
    const load = () => dispatchCreateAttempt(path, key, { name, content });
    const attempt = await load();
    if (attempt.body.name !== name || attempt.body.content !== content) {
      throw new Error(`Invalid saved Dispatch ledger day request for ${project} ${day}`);
    }
    const proof = { confirm: attempt.recordConfirmed, writingSession: attempt.actor.id };
    const terminal = (saved: typeof attempt): DayCreateResult | undefined => {
      if (saved.refusal) return { status: "refused", code: saved.refusal, ...proof };
      if (saved.confirmed) return { status: "confirmed", ...proof };
      if (saved.committed) return { status: "committed_no_receipt", ...proof };
      if (!saved.replayable) return { status: "expired", key: saved.key, ...proof };
    };
    const saved = terminal(attempt);
    if (saved) return saved;
    if (attempt.started) {
      const document = await readRecordDocument(
        dispatchLedgerGet,
        project,
        recordSlug(day),
        `ledger day ${project}/${day}`
      );
      if (document) {
        if (await hasProjectDayCreateReceipt(dispatchLedgerGet, document, day, attempt.actor.id)) {
          await attempt.recordConfirmed();
          return { status: "confirmed", ...proof };
        }
        return {
          status: "uncertain",
          detail: "The existing ledger day has no matching first-version receipt",
          ...proof,
        };
      }
    }
    const result = await captureDispatchLedgerCreate(
      project,
      name,
      content,
      attempt.key,
      attempt.actor,
      { timeoutMs: ledgerCommandTimeoutMs, beforeSpawn: attempt.beforeSpawn }
    );
    const outcome = decodeDispatchCreateOutcome(result);
    if (outcome.status === "refused") await attempt.recordRefusal(outcome.code);
    if (outcome.status === "committed_no_receipt") await attempt.recordCommitted();
    if (outcome.status === "uncertain" && result.code === 77) {
      const state = terminal(await load());
      if (state) return state;
    }
    return { ...outcome, ...proof };
  });
}

export async function* unconfirmedProjectDayCreates(ref: string) {
  const project = /^dispatch:\/\/([A-Z][A-Z0-9]*)$/.exec(ref)?.[1];
  if (!project) return;
  const path = createPath(project);
  for (const attempt of await pendingDispatchCreates(path)) {
    checkWakeDeadline();
    if (!attempt.committed && (attempt.replayable || attempt.firstPostAt > Date.now())) continue;
    const day = dayOfDocument(stringField(attempt.body, "name"));
    if (
      !day ||
      attempt.body.content !== dayHeading(day) ||
      attempt.key !== dayCreateKey(project, day)
    ) {
      continue;
    }
    const slug = recordSlug(day);
    const target = `${ref}/artifact/${slug}`;
    const confirmed = await (async () => {
      const doc = await readCanonicalProjectDay(dispatchLedgerGet, project, day, target);
      return (
        doc !== null && hasProjectDayCreateReceipt(dispatchLedgerGet, doc, day, attempt.session)
      );
    })().catch((error: unknown) => {
      if (error instanceof WakeDeadlineExceeded) throw error;
      checkWakeDeadline();
      return false;
    });
    if (confirmed) {
      const saved = await dispatchCreateAttempt(path, attempt.key, {
        name: recordName(day),
        content: dayHeading(day),
      });
      await saved.recordConfirmed();
    } else {
      yield { key: attempt.key, target, committed: attempt.committed };
    }
  }
}
