import { captureCommand, captureKeyedDispatchCreate, dispatchRetryWindowOpen } from "./commands.ts";
import { DispatchCreateRefused, decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";
import { field, stringField, stringsField } from "./json.ts";

interface NoticeAuthor {
  kind: "session" | "user";
  id: string;
  owner?: string;
  proven?: true;
}

export interface NoticeSource {
  author: NoticeAuthor;
  path: string;
  recipient: string;
  attemptedAt?: string;
  keyed: boolean;
  retried?: true;
  body?: string;
  committed?: true;
  sourceId?: string;
  refusalCode?: string;
}

export type NoticeOperation = "comment" | "ask";

export interface OwnerNotice {
  key: string;
  at: string;
  source?: NoticeSource;
  checkpoint(source: NoticeSource): Promise<void>;
  unattributed(operation: NoticeOperation): Promise<void>;
}

export interface NativeNoticeReceipt {
  id: string;
  eventId?: number;
}

interface NativeNotice {
  notice: OwnerNotice;
  path: string;
  body: string;
  recipient: string;
  operation: NoticeOperation;
}

const identityPath = "/api/v1/whoami";
const commentEventPageSize = 100;

export function parseNoticeSource(value: unknown): NoticeSource | undefined {
  const author = field(value, "author");
  const kind = field(author, "kind");
  const id = stringField(author, "id");
  const owner = stringField(author, "owner");
  const proven = field(author, "proven");
  const path = stringField(value, "path");
  const recipient = stringField(value, "recipient");
  const keyed = field(value, "keyed");
  const attemptedAt = field(value, "attemptedAt");
  const retried = field(value, "retried");
  const body = field(value, "body");
  const committed = field(value, "committed");
  const sourceId = field(value, "sourceId");
  const refusalCode = field(value, "refusalCode");
  if (
    (kind !== "user" && kind !== "session") ||
    !id ||
    !path ||
    !recipient ||
    typeof keyed !== "boolean" ||
    (kind === "session" && proven !== true) ||
    (proven !== undefined && proven !== true) ||
    (field(author, "owner") !== undefined && !owner) ||
    (attemptedAt !== undefined &&
      (typeof attemptedAt !== "string" || !Number.isFinite(Date.parse(attemptedAt)))) ||
    (retried !== undefined && (keyed || retried !== true)) ||
    (body !== undefined && (!keyed || typeof body !== "string" || !body)) ||
    (committed !== undefined && (!keyed || committed !== true)) ||
    (refusalCode !== undefined &&
      (!keyed || committed || typeof refusalCode !== "string" || !refusalCode.trim())) ||
    (sourceId !== undefined && (!committed || typeof sourceId !== "string" || !sourceId))
  )
    return;
  return {
    author: { kind, id, ...(owner && { owner }), ...(proven && { proven }) },
    path,
    recipient,
    keyed,
    ...(attemptedAt !== undefined && { attemptedAt }),
    ...(retried !== undefined && { retried }),
    ...(body !== undefined && { body }),
    ...(committed !== undefined && { committed }),
    ...(sourceId !== undefined && { sourceId }),
    ...(refusalCode !== undefined && { refusalCode }),
  };
}

async function read(path: string): Promise<unknown> {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  if (result.code !== 0) throw new Error(`Dispatch notice lookup failed: ${result.stderr.trim()}`);
  return JSON.parse(result.stdout);
}

function caller(value: unknown): NoticeAuthor {
  const kind = field(value, "kind");
  const session = stringField(value, "session");
  const owner = stringField(value, "owner");
  if (kind === "agent" && session)
    return { kind: "session", id: session, proven: true, ...(owner && { owner }) };
  throw new Error("Dispatch did not identify the notice sender");
}

function sameAuthor(row: unknown, expected: NoticeAuthor): boolean {
  const token = field(field(row, "act"), "token_id");
  return (
    expected.kind === "session" &&
    field(row, "kind") === "session" &&
    (token === undefined || token === "") &&
    field(row, "id") === expected.id &&
    (!expected.owner || field(row, "owner") === expected.owner) &&
    (!expected.proven || field(row, "proven") === true)
  );
}

function sameKeyOwner(current: NoticeAuthor, original: NoticeAuthor): boolean {
  if (current.kind !== original.kind || current.owner !== original.owner) return false;
  return sameAuthor(current, original) || (current.kind === "session" && Boolean(current.owner));
}

function numbered(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function uneditedComment(row: unknown): void {
  if (field(row, "edited_at") !== null)
    throw new Error("The exact Dispatch notice comment was edited or has no readable edit status");
}

export async function sendNativeNotice({
  notice,
  path,
  recipient,
  body,
  operation,
}: NativeNotice): Promise<NativeNoticeReceipt> {
  const question = operation === "ask";
  const address = question ? "" : `[Owner](dispatch://person/${recipient})\n\n`;
  const marker = `Owner proxy notice ${notice.key}.`;
  const text = `${address}${body.trimEnd()}\n\n${marker}`.replace(/\r\n?/g, "\n");
  const bodyField = question ? "question" : "body";
  const listPath = question ? `${path}?state=all` : path;
  const root = path.slice(0, path.lastIndexOf("/"));
  const issue = root.startsWith("/api/v1/issues/");
  const scopeField = issue ? "issue_key" : "artifact_id";
  const scopeId = decodeURIComponent(root.slice(root.lastIndexOf("/") + 1));
  const inScope = (row: unknown) => field(row, scopeField) === scopeId;
  const previous = notice.source;
  if (previous && (previous.path !== path || previous.recipient !== recipient))
    throw new Error("The owner notice destination changed after a send was attempted");

  const author = previous?.author ?? caller(await read(identityPath));
  const actor = { kind: author.kind, id: author.id };
  const input = question
    ? { asked_of: recipient, question: text, actor }
    : { body: text, mentions: [{ target: `person:${recipient}` }], actor };
  const bytes = JSON.stringify(input);
  if (previous?.body !== undefined && previous.body !== bytes)
    throw new Error("The owner notice body changed after a send was attempted");

  const exactBody = (row: unknown) =>
    inScope(row) &&
    field(row, bodyField) === text &&
    !field(row, "deleted_at") &&
    sameAuthor(field(row, "author"), author) &&
    (!question || field(row, "asked_of") === recipient);
  const askReceipt = async (row: unknown): Promise<NativeNoticeReceipt> => {
    const id = stringField(row, "id");
    const eventId = field(row, "opened_event_id");
    if (!numbered(eventId)) throw new Error("The Inbox notice has no numbered ask.opened event");
    const events = await read(`${root}/events?ids=${eventId}`);
    const event = Array.isArray(events) && events.length === 1 ? events[0] : undefined;
    const opened = field(event, "payload");
    if (
      field(event, "id") !== eventId ||
      field(event, "type") !== "ask.opened" ||
      !inScope(event) ||
      field(opened, "id") !== id ||
      field(opened, "restored") === true ||
      !sameAuthor(field(event, "actor"), author) ||
      !exactBody(opened)
    )
      throw new Error("The numbered ask.opened event does not prove the exact Inbox notice");
    return { id, eventId };
  };
  const joinedComment = async (id: string): Promise<NativeNoticeReceipt | undefined> => {
    const matchesSource = (event: unknown) => {
      const payload = field(event, "payload");
      const eventActor = field(event, "actor");
      return (
        field(event, "type") === "comment.created" &&
        inScope(event) &&
        field(payload, "id") === id &&
        exactBody(payload) &&
        field(payload, "edited_at") === null &&
        stringsField(payload, "thread_logins").includes(recipient) &&
        sameAuthor(eventActor, author)
      );
    };
    const firstPage = `${root}/events?order=desc&limit=${commentEventPageSize}`;
    let before: number | undefined;
    while (true) {
      const events = await read(before === undefined ? firstPage : `${firstPage}&before=${before}`);
      if (!Array.isArray(events))
        throw new Error("Dispatch returned an unreadable comment event list");
      const matches = events.filter(matchesSource);
      if (matches.length) {
        const eventId = field(matches[0], "id");
        if (matches.length === 1 && numbered(eventId)) return { id, eventId };
        return;
      }
      if (events.length < commentEventPageSize) return;
      const next = field(events.at(-1), "seq");
      if (!numbered(next) || (before !== undefined && next >= before))
        throw new Error("Dispatch did not advance through the comment event list");
      before = next;
    }
  };
  let listedCommentId: string | undefined;
  const lookup = async (committed = false): Promise<NativeNoticeReceipt | undefined> => {
    const rows = await read(listPath);
    if (
      !Array.isArray(rows) ||
      rows.some(
        (row) =>
          typeof field(row, bodyField) !== "string" ||
          !stringField(row, "id") ||
          !stringField(field(row, "author"), "kind") ||
          !stringField(field(row, "author"), "id")
      )
    )
      throw new Error("Dispatch returned an unreadable notice list");
    const matches = rows.filter(exactBody);
    if (matches.length > 1) throw new Error("Dispatch returned multiple exact notice receipts");
    const row = matches[0];
    if (!row) {
      if (
        previous &&
        rows.some(
          (candidate) =>
            stringField(candidate, bodyField).trimEnd().endsWith(marker) &&
            sameAuthor(field(candidate, "author"), author)
        )
      )
        throw new Error("A stored notice from the original sender could not be reconciled");
      return;
    }
    if (question) return askReceipt(row);
    uneditedComment(row);
    const id = stringField(row, "id");
    const expectedId = previous?.sourceId ?? listedCommentId;
    if (expectedId && id !== expectedId)
      throw new Error("The Dispatch notice comment no longer matches its saved source");
    if (committed) return joinedComment(id);
    if (stringsField(row, "people").includes(recipient)) return { id };
    listedCommentId = id;
    if (field(row, "people") !== undefined || !previous?.keyed)
      throw new Error("The exact Dispatch notice comment did not confirm the owner recipient");
  };
  const recoverCommitted = async (): Promise<NativeNoticeReceipt> => {
    let receipt: NativeNoticeReceipt | undefined;
    try {
      receipt = await lookup(true);
    } catch (error) {
      await notice.unattributed(operation);
      throw error;
    }
    if (receipt) return receipt;
    await notice.unattributed(operation);
    throw new Error("Dispatch committed the notice without an attributable source receipt");
  };

  if (previous?.committed) return recoverCommitted();
  const existing = await lookup();
  if (existing) return existing;
  if (previous) {
    if (!previous.keyed) throw new Error("A legacy unkeyed notice has no source receipt");
    if (!dispatchRetryWindowOpen(previous.attemptedAt ?? notice.at))
      throw new Error("The Dispatch notice replay window has expired");
    if (!sameKeyOwner(caller(await read(identityPath)), author))
      throw new Error("The authenticated notice owner changed after a send was attempted");
  }

  let source = previous;
  const result = await captureKeyedDispatchCreate(path, notice.key, input, {
    timeoutMs: 30_000,
    keyedOutcome: true,
    async beforePost() {
      if (source) {
        if (!dispatchRetryWindowOpen(source.attemptedAt ?? notice.at))
          throw new Error("The Dispatch notice replay window has expired");
        return;
      }
      const fresh = {
        author,
        path,
        recipient,
        keyed: true,
        body: bytes,
        attemptedAt: new Date().toISOString(),
      };
      await notice.checkpoint(fresh);
      source = fresh;
    },
  });
  const outcome = decodeDispatchCreateOutcome(result);
  const { status } = outcome;
  if (status === "committed_no_receipt") {
    if (!source) throw new Error("Dispatch committed a notice without a send checkpoint");
    await notice.checkpoint({
      ...source,
      body: bytes,
      committed: true,
      ...(listedCommentId && { sourceId: listedCommentId }),
    });
    return recoverCommitted();
  }
  if (status === "in_flight") {
    const receipt = await lookup();
    if (receipt) return receipt;
    throw new Error("Dispatch is still writing the notice");
  }
  if (status === "refused") {
    if (!source) throw new Error("Dispatch returned a notice refusal without a send checkpoint");
    await notice.checkpoint({ ...source, refusalCode: outcome.code });
    throw new DispatchCreateRefused(outcome.code);
  }
  if (status === "uncertain") throw new Error(outcome.detail);
  if (status !== "created" && status !== "replayed")
    throw new Error("Dispatch returned no keyed notice receipt");
  const { receipt } = outcome;
  const id = stringField(receipt, "id");
  if (!id || !exactBody(receipt) || (listedCommentId && id !== listedCommentId))
    throw new Error("Dispatch returned no native receipt for the exact notice");
  if (question) return askReceipt(receipt);
  uneditedComment(receipt);
  if (!stringsField(receipt, "people").includes(recipient))
    throw new Error("The exact Dispatch notice comment did not confirm the owner recipient");
  return { id };
}
