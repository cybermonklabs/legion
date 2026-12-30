import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureDispatchNoticeCommand } from "./commands.ts";
import { field, stringField, stringsField } from "./json.ts";
import { sendWakeReportPost } from "./wake-report-limit.ts";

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
}

export interface OwnerNotice {
  key: string;
  at: string;
  source?: NoticeSource;
  checkpoint(source: NoticeSource): Promise<void>;
}

export interface NativeNoticeReceipt {
  id: string;
  eventId?: number;
}

type Read = (path: string) => Promise<unknown>;
type Post = (body: string, author: NoticeAuthor) => Promise<unknown>;

const replayWindowMs = 24 * 60 * 60 * 1000;
const identityPath = "/api/v1/whoami";

export function parseNoticeSource(value: unknown): NoticeSource | undefined {
  const author = field(value, "author");
  const kind = field(author, "kind");
  const id = stringField(author, "id");
  const owner = stringField(author, "owner");
  const proven = field(author, "proven") === true;
  const path = stringField(value, "path");
  const recipient = stringField(value, "recipient");
  const keyed = field(value, "keyed");
  const attemptedAt = stringField(value, "attemptedAt");
  const retried = field(value, "retried");
  const hasProven = field(author, "proven") !== undefined;
  const hasOwner = field(author, "owner") !== undefined;
  const hasAttemptedAt = field(value, "attemptedAt") !== undefined;
  if (
    (kind !== "user" && kind !== "session") ||
    !id ||
    !path ||
    !recipient ||
    typeof keyed !== "boolean"
  )
    return;
  if ((kind === "session" && !proven) || (hasProven && !proven) || (hasOwner && !owner)) return;
  if (hasAttemptedAt && !Number.isFinite(Date.parse(attemptedAt))) return;
  if (retried !== undefined && (keyed || retried !== true)) return;
  return {
    author: { kind, id, ...(owner && { owner }), ...(proven && { proven: true }) },
    path,
    recipient,
    keyed,
    ...(attemptedAt && { attemptedAt }),
    ...(retried && { retried: true }),
  };
}

function caller(value: unknown): NoticeAuthor {
  const kind = field(value, "kind");
  const login = stringField(value, "login");
  if (kind === "user" && login) return { kind: "user", id: login };
  const session = stringField(value, "session");
  const owner = stringField(value, "owner");
  if (kind === "agent" && session)
    return { kind: "session", id: session, proven: true, ...(owner && { owner }) };
  throw new Error("Dispatch did not identify the notice sender");
}

function sameAuthor(row: unknown, expected: NoticeAuthor): boolean {
  return (
    field(row, "kind") === expected.kind &&
    field(row, "id") === expected.id &&
    (!expected.owner || field(row, "owner") === expected.owner) &&
    (!expected.proven || field(row, "proven") === true)
  );
}

interface NativeNotice {
  notice: OwnerNotice;
  path: string;
  body: string;
  recipient: string;
  question: boolean;
}

async function deliverNative(
  { notice, path, recipient, body, question }: NativeNotice,
  read: Read,
  post: Post,
  keyed: boolean,
  summarize: (count: number) => Promise<void>
): Promise<NativeNoticeReceipt> {
  const address = question ? "" : `[Owner](dispatch://person/${recipient})\n\n`;
  const marker = `Owner proxy notice ${notice.key}.`;
  const payload = `${address}${body.trimEnd()}\n\n${marker}`.replace(/\r\n?/g, "\n");
  const bodyField = question ? "question" : "body";
  const listPath = question ? `${path}?state=all` : path;
  const previous = notice.source;
  if (previous && (previous.path !== path || previous.recipient !== recipient)) {
    throw new Error("The owner notice destination changed after a send was attempted");
  }
  let author = previous?.author ?? caller(await read(identityPath));
  const exactBody = (row: unknown) =>
    stringField(row, bodyField) === payload &&
    !field(row, "deleted_at") &&
    sameAuthor(field(row, "author"), author) &&
    (!question || field(row, "asked_of") === recipient);
  const receiptOf = async (row: unknown): Promise<NativeNoticeReceipt | undefined> => {
    const id = stringField(row, "id");
    if (!id || !exactBody(row)) return;
    if (!question) {
      if (field(row, "edited_at") !== null) {
        throw new Error(
          "The exact Dispatch notice comment was edited or has no readable edit status"
        );
      }
      if (!stringsField(row, "people").includes(recipient)) {
        throw new Error("The exact Dispatch notice comment did not confirm the owner recipient");
      }
      return { id };
    }
    const eventId = field(row, "opened_event_id");
    if (typeof eventId !== "number" || !Number.isSafeInteger(eventId) || eventId <= 0) {
      throw new Error("The Inbox notice has no numbered ask.opened event");
    }
    const root = path.slice(0, -"/asks".length);
    const scopeField = root.startsWith("/api/v1/issues/") ? "issue_key" : "artifact_id";
    const scopeId = decodeURIComponent(root.slice(root.lastIndexOf("/") + 1));
    const events = await read(`${root}/events?ids=${eventId}`);
    const event = Array.isArray(events) && events.length === 1 ? events[0] : undefined;
    const opened = field(event, "payload");
    if (
      field(event, "id") !== eventId ||
      field(event, "type") !== "ask.opened" ||
      field(event, scopeField) !== scopeId ||
      field(opened, scopeField) !== scopeId ||
      field(opened, "id") !== id ||
      field(opened, "restored") === true ||
      !sameAuthor(field(event, "actor"), author) ||
      !exactBody(opened)
    ) {
      throw new Error("The numbered ask.opened event does not prove the exact Inbox notice");
    }
    return { id, eventId };
  };
  const lookup = async () => {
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
    ) {
      throw new Error("Dispatch returned an unreadable notice list");
    }
    const matches = rows.filter(exactBody);
    if (matches.length > 1) throw new Error("Dispatch returned multiple exact notice receipts");
    if (
      previous &&
      !matches.length &&
      rows.some(
        (row) =>
          stringField(row, bodyField).trimEnd().endsWith(marker) &&
          sameAuthor(field(row, "author"), author)
      )
    ) {
      throw new Error("A stored notice from the original sender could not be reconciled");
    }
    return receiptOf(matches[0]);
  };
  const existing = await lookup();
  if (existing) return existing;
  if (previous) {
    const age = Date.now() - Date.parse(previous.attemptedAt ?? notice.at);
    if (!(age >= 0 && age < replayWindowMs))
      throw new Error("The Dispatch notice replay window has expired");
    if (previous.keyed !== keyed)
      throw new Error("The notice transport changed after a send was attempted");
    if (previous.retried) throw new Error("The one unkeyed notice retry remains unconfirmed");
    const current = caller(await read(identityPath));
    if (!sameAuthor(current, previous.author) || current.owner !== previous.author.owner) {
      throw new Error("The authenticated notice sender changed after a send was attempted");
    }
    author = current;
  }
  let receipt: NativeNoticeReceipt | undefined;
  const posted = await sendWakeReportPost(
    async () => {
      const answer = await post(payload, author);
      receipt = answer === undefined ? await lookup() : await receiptOf(answer);
    },
    summarize,
    !previous || !keyed
      ? () =>
          notice.checkpoint(
            previous
              ? { ...previous, retried: true }
              : { author, path, recipient, keyed, attemptedAt: new Date().toISOString() }
          )
      : undefined
  );
  if (!posted) throw new Error("Dispatch notice deferred by the wake limit");
  if (!receipt) throw new Error("Dispatch returned no native receipt for the exact notice");
  return receipt;
}

export async function sendNativeNotice(
  delivery: NativeNotice,
  read: Read,
  post: Post,
  summarize: (count: number) => Promise<void>
): Promise<NativeNoticeReceipt> {
  if (delivery.question || process.env.DISPATCH_TOKEN_BROKER !== "1") {
    return deliverNative(delivery, read, post, false, summarize);
  }
  const directory = await mkdtemp(join(tmpdir(), "opx-notice-"));
  const socket = join(directory, "dispatch.sock");
  const ready = join(directory, "ready.sock");
  const request = (path: string, init?: RequestInit) =>
    fetch(`http://dispatch${path}`, {
      ...init,
      unix: socket,
      redirect: "error",
      signal: AbortSignal.timeout(25_000),
    });
  const started = Promise.withResolvers<void>();
  const finished = Promise.withResolvers<void>();
  try {
    const handoff = Bun.serve({
      unix: ready,
      async fetch() {
        started.resolve();
        await finished.promise;
        return new Response(null, { status: 204 });
      },
    });
    const proxy = captureDispatchNoticeCommand(
      [
        "dispatch",
        "proxy",
        "--socket",
        socket,
        "--",
        process.execPath,
        "-e",
        'await fetch("http://localhost/ready", { unix: Bun.argv.at(-1) });',
        ready,
      ],
      delivery.path,
      { timeoutMs: 90_000 }
    );
    try {
      const earlyExit = await Promise.race([started.promise, proxy]);
      if (earlyExit) {
        const detail = (earlyExit.stderr || earlyExit.stdout).trim();
        throw new Error(`Dispatch notice proxy did not start${detail ? `: ${detail}` : ""}`);
      }
      return await deliverNative(
        delivery,
        async (path) => {
          const response = await request(path);
          if (response.status !== 200)
            throw new Error(`Dispatch notice lookup returned ${response.status}`);
          return response.json();
        },
        async (body, author) => {
          const { key } = delivery.notice;
          const response = await request(delivery.path, {
            method: "POST",
            headers: { "Content-Type": "application/json", "Idempotency-Key": key },
            body: JSON.stringify({
              body,
              mentions: [{ target: `person:${delivery.recipient}` }],
              actor: { kind: author.kind, id: author.id },
            }),
          });
          if (response.status !== 201 || response.headers.get("Idempotency-Key") !== key) {
            throw new Error(
              `Dispatch did not return a receipt for the keyed notice (HTTP ${response.status})`
            );
          }
          return response.json();
        },
        true,
        summarize
      );
    } finally {
      finished.resolve();
      try {
        await proxy;
      } finally {
        handoff.stop(true);
      }
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}
