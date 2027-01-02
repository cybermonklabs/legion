import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { messageTag } from "@legion/pi-shared/injected-user-turns";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { confirmSessionSave } from "@legion/pi-shared/subagent-session";
import {
  createWriteReceipts,
  sessionEntryStore,
  sessionReceiptMarks,
  type WritePromise,
  type WriteReceipts,
} from "@legion/pi-shared/write-receipts";

type SessionManager = SessionContext["sessionManager"];

export interface OmpWriteReceiptsHost {
  readonly pi: Pick<PiApi, "appendEntry" | "sendUserInput">;
  readonly manager: () => SessionManager | undefined;
  readonly dispatch: (session: string, timeoutMs: number) => Promise<DispatchClient | undefined>;
  readonly isCommand: (body: string) => boolean;
  readonly warn: (text: string) => void;
}

export interface OmpWriteReceipts {
  readonly ledger: WriteReceipts;
  promises(session: string, body: string): WriteReceipts | undefined;
  check(): Promise<void>;
  serve(): Promise<void>;
}

export function writtenRows(
  entries: readonly unknown[],
  sessionId: string,
  owed: readonly WritePromise[]
): WritePromise[] {
  const posts = new Set(owed.map(({ commentId }) => commentId));
  const rows = new Map<string, number>();
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null || !("message" in entry)) continue;
    if (!("type" in entry) || entry.type !== "message") continue;
    const { message } = entry;
    if (typeof message !== "object" || message === null || !("role" in message)) continue;
    const tag = message.role === "user" ? messageTag(message) : undefined;
    if (tag !== undefined && posts.has(tag)) rows.set(tag, (rows.get(tag) ?? 0) + 1);
  }
  const used = new Map(sessionReceiptMarks(entries, sessionId).ended);
  return owed.filter(({ commentId }) => {
    const spent = used.get(commentId) ?? 0;
    if (spent >= (rows.get(commentId) ?? 0)) return false;
    used.set(commentId, spent + 1);
    return true;
  });
}

export function ompWriteReceipts(host: OmpWriteReceiptsHost): OmpWriteReceipts {
  const serving = () => host.manager()?.getSessionId();
  const ledger = createWriteReceipts({
    store: sessionEntryStore({
      sessionId: serving,
      entries: () => host.manager()?.getEntries() ?? [],
      append: (customType, data) => host.pi.appendEntry(customType, data),
    }),
    serving,
    dispatch: async (timeoutMs) => {
      const session = serving();
      return session === undefined ? undefined : await host.dispatch(session, timeoutMs);
    },
    warn: (text) => host.warn(`envoy: ${text}`),
  });

  const checkOnce = async (): Promise<void> => {
    const manager = host.manager();
    if (manager === undefined || manager.flushSyncThenConfirm === undefined) return;
    const sessionId = manager.getSessionId();
    const owed = ledger.owed(sessionId);
    if (owed.length === 0) return;
    const found = writtenRows(manager.getEntries(), sessionId, owed);
    if (found.length === 0) return;
    await confirmSessionSave(manager);
    if (host.manager() !== manager || manager.getSessionId() !== sessionId) return;
    const kept = new Set(
      writtenRows(manager.getEntries(), sessionId, owed).map(({ commentId, attempt }) =>
        handledAttemptKey(commentId, attempt)
      )
    );
    for (const promise of found)
      if (kept.has(handledAttemptKey(promise.commentId, promise.attempt))) ledger.written(promise);
  };

  let checking = Promise.resolve();
  const check = (): Promise<void> => {
    checking = checking.then(checkOnce).catch((error: unknown) => {
      host.warn(
        `envoy: the rows of direct posts owed a write receipt could not be checked; they are checked again at the session's next message — ${messageFor(error)}`
      );
    });
    return checking;
  };

  return {
    ledger,
    promises(session, body) {
      const manager = host.manager();
      return host.pi.sendUserInput !== undefined &&
        !host.isCommand(body) &&
        manager?.getSessionId() === session &&
        manager.getSessionFile() !== undefined &&
        manager.flushSyncThenConfirm !== undefined
        ? ledger
        : undefined;
    },
    check,
    async serve() {
      const session = serving();
      if (session === undefined) return;
      await ledger.serve(session);
      await check();
    },
  };
}
