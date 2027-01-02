import { mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import {
  type DispatchClient,
  writeReceiptRefusedForGood,
} from "@legion/envoy-client/dispatch-http";
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { retryPauseMs } from "@legion/envoy-client/host/record-delivery";
import {
  type Binding,
  type ConfirmedHostRecords,
  receiptCoversRow,
  sameRow,
} from "@legion/envoy-client/host/records";
import { z } from "zod";
import { customEntries } from "./custom-entry";
import { handledAttemptKey } from "./dispatch-user-turn";

export interface WritePromise {
  readonly sessionId: string;
  readonly commentId: string;
  readonly attempt: number;
}

export interface WriteReceiptStore {
  load(sessionId: string): Promise<readonly WritePromise[]>;
  keep(promise: WritePromise): Promise<void>;
  remove(promise: WritePromise): Promise<void>;
}

export interface WriteReceiptsHost {
  readonly store: WriteReceiptStore;
  readonly serving: () => string | undefined;
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>;
  readonly warn: (text: string) => void;
  readonly now?: (() => number) | undefined;
  readonly later?: ((run: () => void, ms: number) => void) | undefined;
}

export interface WriteReceipts {
  promise(promise: WritePromise): void;
  serve(sessionId: string): Promise<void>;
  owed(sessionId: string): readonly WritePromise[];
  written(promise: WritePromise): void;
  idle(): Promise<void>;
  settle(signal: AbortSignal): Promise<void>;
}

export const WRITE_RECEIPT_RETRY_FIRST_MS = 1_000;

const SETTLE_PACE_MS = 20;

interface Retry {
  tries: number;
  at: number;
}

interface Entry {
  readonly promise: WritePromise;
  readonly keeps: Retry;
  readonly sends: Retry;
  seen: boolean;
  kept: boolean;
  storing: boolean;
  sending: boolean;
  stored: Promise<void>;
}

const keyOf = ({ sessionId, commentId, attempt }: WritePromise): string =>
  JSON.stringify([sessionId, commentId, attempt]);

const named = ({ commentId, attempt }: WritePromise): string =>
  `the direct post ${commentId}, attempt ${attempt}`;

export function createWriteReceipts(host: WriteReceiptsHost): WriteReceipts {
  const entries = new Map<string, Entry>();
  const loaded = new Set<string>();
  const work = new Set<Promise<void>>();
  const now = host.now ?? Date.now;
  const later =
    host.later ??
    ((run: () => void, ms: number) => {
      setTimeout(run, ms).unref();
    });

  const track = (task: Promise<void>): Promise<void> => {
    work.add(task);
    const done = () => work.delete(task);
    void task.then(done, done);
    return task;
  };

  const add = (promise: WritePromise, kept: boolean): Entry => {
    const held = entries.get(keyOf(promise));
    if (held !== undefined) return held;
    const entry: Entry = {
      promise,
      keeps: { tries: 0, at: 0 },
      sends: { tries: 0, at: 0 },
      seen: false,
      kept,
      storing: false,
      sending: false,
      stored: Promise.resolve(),
    };
    entries.set(keyOf(promise), entry);
    return entry;
  };

  const retryLater = (retry: Retry, warning: string): void => {
    if (retry.tries === 0) host.warn(warning);
    const pause = retryPauseMs(retry.tries, WRITE_RECEIPT_RETRY_FIRST_MS);
    retry.tries += 1;
    retry.at = now() + pause;
    later(pump, pause);
  };

  const keep = (entry: Entry): void => {
    entry.storing = true;
    entry.stored = track(
      entry.stored.then(async () => {
        try {
          await host.store.keep(entry.promise);
          entry.kept = true;
        } catch (error) {
          retryLater(
            entry.keeps,
            `could not keep the write receipt of ${named(entry.promise)}, so a restart before it is kept sends none — ${messageFor(error)}`
          );
        } finally {
          entry.storing = false;
        }
      })
    );
  };

  const end = (entry: Entry): void => {
    entries.delete(keyOf(entry.promise));
    entry.stored = track(
      entry.stored.then(async () => {
        if (!entry.kept) return;
        await host.store.remove(entry.promise).catch((error: unknown) => {
          host.warn(
            `could not drop the kept write receipt of ${named(entry.promise)}, which a restart sends again — ${messageFor(error)}`
          );
        });
      })
    );
  };

  const send = (entry: Entry): void => {
    entry.sending = true;
    const { sessionId, commentId, attempt } = entry.promise;
    const sending = async () => {
      try {
        const client = await host.dispatch(USER_TURN_ACCEPT_TIMEOUT_MS.comment);
        if (host.serving() !== sessionId) return;
        if (client === undefined) throw new Error("this session has no Dispatch credential");
        await client.recordCommentWritten(commentId, attempt, {
          actor: { id: sessionId, kind: "session" },
        });
      } catch (error) {
        if (!writeReceiptRefusedForGood(error)) {
          retryLater(
            entry.sends,
            `could not send the write receipt of ${named(entry.promise)}; it is kept and sent again — ${messageFor(error)}`
          );
          return;
        }
        host.warn(
          `Dispatch refused the write receipt of ${named(entry.promise)}, so it is not sent again — ${messageFor(error)}`
        );
      } finally {
        entry.sending = false;
      }
      end(entry);
    };
    void track(sending());
  };

  function pump(): void {
    const sessionId = host.serving();
    const at = now();
    for (const entry of [...entries.values()]) {
      if (!entry.kept && !entry.storing && entry.keeps.at <= at) keep(entry);
      if (
        entry.seen &&
        !entry.sending &&
        entry.sends.at <= at &&
        entry.promise.sessionId === sessionId
      )
        send(entry);
    }
  }

  const idle = async (): Promise<void> => {
    while (work.size > 0) await Promise.allSettled([...work]);
  };

  return {
    promise(promise) {
      add(promise, false);
      pump();
    },
    async serve(sessionId) {
      if (!loaded.has(sessionId)) {
        loaded.add(sessionId);
        try {
          for (const promise of await host.store.load(sessionId)) add(promise, true);
        } catch (error) {
          loaded.delete(sessionId);
          host.warn(
            `could not read the write receipts kept for the session ${sessionId} — ${messageFor(error)}`
          );
        }
      }
      pump();
    },
    owed(sessionId) {
      return [...entries.values()]
        .filter(({ promise }) => promise.sessionId === sessionId)
        .map(({ promise }) => promise)
        .sort((left, right) => left.attempt - right.attempt);
    },
    written(promise) {
      const entry = entries.get(keyOf(promise));
      if (entry === undefined || entry.seen) return;
      entry.seen = true;
      pump();
    },
    idle,
    async settle(signal) {
      const stopped = Promise.withResolvers<void>();
      if (signal.aborted) stopped.resolve();
      else signal.addEventListener("abort", () => stopped.resolve(), { once: true });
      for (;;) {
        pump();
        await Promise.race([idle(), stopped.promise]);
        const sessionId = host.serving();
        const open = [...entries.values()].some(
          ({ promise, kept, seen }) => promise.sessionId === sessionId && (!kept || seen)
        );
        if (signal.aborted || !open) return;
        const paced = Promise.withResolvers<void>();
        later(paced.resolve, SETTLE_PACE_MS);
        await Promise.race([paced.promise, stopped.promise]);
      }
    },
  };
}

export const WRITE_RECEIPT_ENTRY = "envoy-dispatch-write-receipt";

const WriteReceiptMarkSchema = /* @__PURE__ */ lazySchema("WriteReceiptMarkSchema", () =>
  z.object({
    session_id: z.string().min(1),
    comment_id: z.string().min(1),
    attempt: z.number().int().positive(),
    state: z.enum(["promised", "ended"]),
  })
);

export interface SessionReceiptMarks {
  readonly promised: readonly WritePromise[];
  readonly ended: ReadonlyMap<string, number>;
}

export function sessionReceiptMarks(
  entries: readonly unknown[],
  sessionId: string
): SessionReceiptMarks {
  const last = new Map<string, z.infer<typeof WriteReceiptMarkSchema>>();
  for (const data of customEntries(entries, WRITE_RECEIPT_ENTRY)) {
    const read = WriteReceiptMarkSchema.safeParse(data);
    if (read.success && read.data.session_id === sessionId)
      last.set(handledAttemptKey(read.data.comment_id, read.data.attempt), read.data);
  }
  const promised: WritePromise[] = [];
  const ended = new Map<string, number>();
  for (const mark of last.values()) {
    if (mark.state === "ended") ended.set(mark.comment_id, (ended.get(mark.comment_id) ?? 0) + 1);
    else promised.push({ sessionId, commentId: mark.comment_id, attempt: mark.attempt });
  }
  return { promised, ended };
}

export interface SessionEntries {
  readonly sessionId: () => string | undefined;
  readonly entries: () => readonly unknown[];
  readonly append: (customType: string, data: unknown) => void;
}

export function sessionEntryStore(session: SessionEntries): WriteReceiptStore {
  const open = (sessionId: string): void => {
    if (session.sessionId() !== sessionId)
      throw new Error(`the session ${sessionId} is not the one open here`);
  };
  const mark = async (promise: WritePromise, state: "promised" | "ended"): Promise<void> => {
    open(promise.sessionId);
    session.append(WRITE_RECEIPT_ENTRY, {
      session_id: promise.sessionId,
      comment_id: promise.commentId,
      attempt: promise.attempt,
      state,
    });
  };
  return {
    async load(sessionId) {
      open(sessionId);
      return sessionReceiptMarks(session.entries(), sessionId).promised;
    },
    keep: (promise) => mark(promise, "promised"),
    remove: (promise) => mark(promise, "ended"),
  };
}

export const PROMISED_SUFFIX = ".promised";

const PROMISE_FILE_SUFFIX = ".json";

const PromiseFileSchema = /* @__PURE__ */ lazySchema("PromiseFileSchema", () =>
  z.object({ comment_id: z.string().min(1), attempt: z.number().int().positive() })
);

export function promiseFileStore(turns: string, warn: (text: string) => void): WriteReceiptStore {
  const folder = (sessionId: string) =>
    join(turns, `${encodeURIComponent(sessionId)}${PROMISED_SUFFIX}`);
  const file = ({ sessionId, commentId, attempt }: WritePromise) =>
    join(
      folder(sessionId),
      `${encodeURIComponent(handledAttemptKey(commentId, attempt))}${PROMISE_FILE_SUFFIX}`
    );
  return {
    async load(sessionId) {
      const names = await readdir(folder(sessionId)).catch((error: unknown) => {
        if (hasErrnoCode(error, "ENOENT")) return [];
        throw error;
      });
      const kept: WritePromise[] = [];
      for (const name of names.filter((each) => each.endsWith(PROMISE_FILE_SUFFIX))) {
        const path = join(folder(sessionId), name);
        try {
          const read = PromiseFileSchema.parse(JSON.parse(await readFile(path, "utf8")));
          kept.push({ sessionId, commentId: read.comment_id, attempt: read.attempt });
        } catch (error) {
          warn(
            `could not read the kept write receipt ${path}, so it is not sent — ${messageFor(error)}`
          );
        }
      }
      return kept;
    },
    async keep(promise) {
      const path = file(promise);
      const temporary = `${path}.${process.pid}.${crypto.randomUUID()}.tmp`;
      await mkdir(folder(promise.sessionId), { recursive: true, mode: 0o700 });
      try {
        const text = JSON.stringify({ comment_id: promise.commentId, attempt: promise.attempt });
        await writeFile(temporary, `${text}\n`, { mode: 0o600 });
        await rename(temporary, path);
      } catch (error) {
        await rm(temporary, { force: true });
        throw error;
      }
    },
    remove: (promise) => rm(file(promise), { force: true }),
  };
}

export function promiseOf(identity: HandledIdentity): WritePromise | undefined {
  const { person } = identity;
  return person?.resource === "comment"
    ? { sessionId: identity.sessionId, commentId: person.id, attempt: person.attempt }
    : undefined;
}

export async function writtenInRecords(
  records: ConfirmedHostRecords,
  binding: Binding,
  owed: readonly WritePromise[]
): Promise<WritePromise[]> {
  const wanted = new Set(owed.map(keyOf));
  const view = await records.read(binding);
  if (view.kind !== "found") return [];
  const written: WritePromise[] = [];
  for (const completion of view.value.completions) {
    const promise = promiseOf(completion.identity);
    if (promise === undefined || !wanted.has(keyOf(promise))) continue;
    if (completion.outcome.kind !== "conversation" && completion.displayEffect === undefined)
      continue;
    const row = await records.findRow(binding, completion.identity);
    if (row.kind !== "found") continue;
    const confirmed = await records.confirmRow(binding, row.value);
    if (
      confirmed.kind === "found" &&
      sameRow(row.value, confirmed.value.row) &&
      receiptCoversRow(confirmed.value.receipt, row.value)
    )
      written.push(promise);
  }
  return written;
}
