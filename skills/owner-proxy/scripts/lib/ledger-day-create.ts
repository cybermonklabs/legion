import {
  captureCommand,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchCreateKey,
  dispatchCreateStore,
  dispatchKeyedRuntime,
  Unreadable,
} from "./commands.ts";
import {
  type DispatchCreateRecovery,
  isDispatchCreateExpired,
  pendingDispatchCreates,
  proxySession,
  recoverDispatchCreate,
  savedDispatchCreateAttempts,
  supersedeDispatchCreate,
} from "./dispatch-create-attempt.ts";
import { savedDispatchCreateResumeKey } from "./dispatch-create-journal.ts";
import { DispatchCreateRefused, matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import { requireDispatchKeySession } from "./dispatch-key-credential.ts";
import {
  readDispatchArtifactLogin,
  sessionDispatchArtifactPost,
} from "./dispatch-keyed-artifact.ts";
import { field, listField, stringField } from "./json.ts";
import {
  artifactCreateBody,
  artifactCreatePath,
  type CommandText,
  type RecordDocument,
  readRecordDocument,
  recordName,
  recordSlug,
} from "./record-doc.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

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

function previousCreatePath(project: string): string {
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

async function readProjectDayReceipt(
  project: string,
  day: string,
  session: string,
  previousSession?: string
) {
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
      `/api/v2/artifacts/${encodeURIComponent(doc.artifactId)}/versions/1`
    );
    const authors = listField(response.body, "authors");
    return response.status === 200 &&
      field(response.body, "number") === 1 &&
      stringField(response.body, "markdown").trimEnd() === dayHeading(day).trimEnd() &&
      authors.length === 1 &&
      (matchesDispatchCreateActor(authors[0], session) ||
        (!!previousSession && matchesDispatchCreateActor(authors[0], previousSession)))
      ? doc.artifactId
      : null;
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    checkWakeDeadline();
    return null;
  }
}

async function dayTransport(): Promise<
  Required<Pick<DispatchCreateRecovery, "login" | "verifySession" | "postUnkeyedArtifact">>
> {
  const origin = process.env.DISPATCH_URL?.trim();
  if (!origin) throw new Error("DISPATCH_URL is required for a project day upload");
  const options = {
    mode: "session" as const,
    origin,
    runtime: dispatchKeyedRuntime,
    timeoutMs: ledgerCommandTimeoutMs,
    ledgerOnly: true,
  };
  const login = await readDispatchArtifactLogin(options);
  const upload = sessionDispatchArtifactPost(options);
  return {
    login,
    async verifySession(session) {
      requireDispatchKeySession(login, session);
    },
    postUnkeyedArtifact(attempt) {
      return upload({
        path: attempt.endpoint,
        body: { ...attempt.body, actor: attempt.actor },
        login: attempt.login,
        beforeSpawn: attempt.beforeSpawn,
      });
    },
  };
}

async function savedProjectDay(path: string, logicalKey: string, previousPaths: readonly string[]) {
  const attempts = await savedDispatchCreateAttempts(
    path,
    { logicalKey, previousPaths },
    dispatchCreateStore
  );
  const active = attempts?.get(savedDispatchCreateResumeKey(path, logicalKey, attempts));
  return { active, successor: attempts?.get(logicalKey)?.supersededBy ?? active?.supersededBy };
}

async function availableDayTransport(started: boolean) {
  try {
    return await dayTransport();
  } catch (error) {
    if (!started || error instanceof WakeDeadlineExceeded) throw error;
    checkWakeDeadline();
    return undefined;
  }
}

async function recoverProjectDay(project: string, day: string, allowUpload: boolean) {
  const path = artifactCreatePath({ project });
  const previousPaths = [previousCreatePath(project)];
  const key = dayCreateKey(project, day);
  const body = artifactCreateBody(recordName(day), dayHeading(day));
  const original = await savedProjectDay(path, key, previousPaths);
  const request = original.active?.request;
  let successor = original.successor;
  let transport: Awaited<ReturnType<typeof availableDayTransport>>;
  const readReceipt: DispatchCreateRecovery["readReceipt"] = ({ actor }) =>
    readProjectDayReceipt(project, day, actor.id);

  if (request && request.keyed !== false && !successor) {
    const result = await recoverDispatchCreate(
      path,
      key,
      body,
      { cutover: { previousPaths, finalBody: () => body }, readReceipt, reconcileOnly: true },
      dispatchCreateStore
    );
    if (result.status === "superseded") {
      successor = result.next;
    } else {
      if (
        !allowUpload ||
        result.status !== "pending" ||
        !isDispatchCreateExpired(original.active?.firstPostAt)
      )
        return result;
      transport = await availableDayTransport(true);
      if (!transport) return result;
      await transport.verifySession(proxySession());
      const prepared = await supersedeDispatchCreate(
        { path, logicalKey: key, previousPaths },
        {
          path,
          logicalKey: dispatchCreateKey("ledger-day-unkeyed", project, day),
          body,
          login: transport.login,
          keyed: false,
        },
        readReceipt,
        dispatchCreateStore
      );
      if (prepared.status === "sent") return prepared;
      successor = prepared.next;
    }
  }

  if (successor && (successor.path !== path || successor.logicalKey === key || !request)) {
    throw new Error("Invalid saved Dispatch ledger replacement");
  }
  const uploadKey = successor?.logicalKey ?? key;
  const active = successor ? (await savedProjectDay(path, uploadKey, [])).active : original.active;
  if (successor && active?.request?.keyed !== false) {
    throw new Error("Missing saved unkeyed Dispatch ledger replacement");
  }
  const canUpload = allowUpload && !active?.confirmed && !active?.committed && !active?.refusal;
  const writer = canUpload
    ? (transport ??
      (await availableDayTransport(successor !== undefined || active?.firstPostAt !== undefined)))
    : undefined;
  return recoverDispatchCreate(
    path,
    uploadKey,
    body,
    {
      cutover: { previousPaths: successor ? [] : previousPaths, finalBody: () => body },
      readReceipt: ({ actor }) =>
        readProjectDayReceipt(project, day, actor.id, successor ? request?.session : undefined),
      keyed: false,
      reconcileOnly: !writer,
      ...writer,
    },
    dispatchCreateStore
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
  const result = await recoverProjectDay(project, day, true);
  if (result.status === "unknown") throw dayCreateProblem(project, day, result.committed);
  if (result.status === "pending") return { status: "uncertain", detail: result.detail };
  return { status: "confirmed" };
}

export async function* unconfirmedProjectDayCreates(ref: string) {
  const project = /^dispatch:\/\/([A-Z][A-Z0-9]*)$/.exec(ref)?.[1];
  if (!project) return;
  const path = artifactCreatePath({ project });
  const previous = previousCreatePath(project);
  const attempts = new Map(
    [
      ...(await pendingDispatchCreates(previous, dispatchCreateStore)),
      ...(await pendingDispatchCreates(path, dispatchCreateStore)),
    ].map((attempt) => [attempt.logicalKey, attempt])
  );
  for (const attempt of attempts.values()) {
    checkWakeDeadline();
    if (attempt.firstPostAt > Date.now()) continue;
    const day = dayOfDocument(stringField(attempt.body, "name"));
    if (!day || attempt.body.content !== dayHeading(day)) continue;
    const key = dayCreateKey(project, day);
    if (attempt.logicalKey !== key) {
      const { successor } = await savedProjectDay(path, key, [previous]);
      if (successor?.path !== path || successor.logicalKey !== attempt.logicalKey) continue;
    }
    const result = await recoverProjectDay(project, day, false).catch((error: unknown) => {
      if (!(error instanceof DispatchCreateRefused)) throw error;
    });
    if (result?.status === "unknown") yield dayCreateProblem(project, day, result.committed);
  }
}
