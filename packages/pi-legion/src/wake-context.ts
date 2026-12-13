import { LegionWakeContext } from "@legion/contracts/legion-api";
import { isHandoffPrompt, isPerRequestMessage, isSideTurn, messageKey } from "@legion/pi-shared/context-request";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import type { WakeContext } from "@legion/pi-shared/wake-context";

const JOURNAL_TYPE = "legion-wake-context";

type JournalManager = Pick<SessionContext["sessionManager"], "getEntries" | "ensureOnDisk">;
interface SavedContext {
  readonly message: {
    readonly role: "custom";
    readonly customType: string;
    readonly content: string;
    readonly display: true;
    readonly timestamp: number;
    readonly details: { readonly id: string; readonly wakeKind: string; readonly eventId?: string };
  };
  after?: string;
}

function journalData(entry: unknown): WakeContext | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry) ||
    entry.type !== "custom" || !("customType" in entry) || entry.customType !== JOURNAL_TYPE) return undefined;
  return LegionWakeContext.parse("data" in entry ? entry.data : undefined);
}

function messageId(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null || !("role" in message) ||
    message.role !== "custom" || !("customType" in message) || message.customType !== JOURNAL_TYPE ||
    !("details" in message) || typeof message.details !== "object" || message.details === null ||
    !("id" in message.details) || typeof message.details.id !== "string") return undefined;
  return message.details.id;
}

function anchorKey(message: unknown): string {
  const id = messageId(message);
  return id === undefined ? messageKey(message) : `wake-context:${id}`;
}

export function createWakeContextJournal(deps: {
  readonly manager: () => JournalManager | undefined;
  readonly appendEntry: PiApi["appendEntry"];
}) {
  const saved = new Map<string, SavedContext>();
  const saving = new Map<string, Promise<void>>();
  const remember = (context: WakeContext): void => {
    if (saved.has(context.id)) return;
    saved.set(context.id, {
      message: {
        role: "custom", customType: JOURNAL_TYPE, content: context.content, display: true,
        timestamp: 0,
        details: { id: context.id, wakeKind: context.wakeKind,
          ...(context.eventId === undefined ? {} : { eventId: context.eventId }) },
      },
    });
  };
  const save = async (context: WakeContext): Promise<void> => {
    if (saved.has(context.id)) return;
    const underway = saving.get(context.id);
    if (underway !== undefined) return underway;
    const manager = deps.manager();
    if (manager === undefined) throw new Error("Legion wake context has no session journal");
    // The pin passes the real SessionManager to extensions, but its readonly type omits flush.
    // ensureOnDisk alone can return with an append still awaiting storage confirmation.
    if (!("flush" in manager) || typeof manager.flush !== "function") {
      throw new Error("Legion wake context requires the host's durable transcript flush");
    }
    const flush: () => Promise<void> = manager.flush.bind(manager);
    const persist = async () => {
      // A rejected flush can leave the host's in-memory entry behind. Retry its persistence,
      // not its append, so a daemon replay cannot create a second usable copy.
      if (!manager.getEntries().some((entry) => journalData(entry)?.id === context.id)) {
        deps.appendEntry(JOURNAL_TYPE, context);
      }
      await manager.ensureOnDisk();
      await flush();
      remember(context);
    };
    const pending = persist();
    saving.set(context.id, pending);
    try {
      await pending;
    } finally {
      saving.delete(context.id);
    }
  };
  return {
    save,
    restore(entries: readonly unknown[]): void {
      saved.clear();
      for (const entry of entries) {
        const context = journalData(entry);
        if (context !== undefined) remember(context);
      }
    },
    messages(messages: readonly unknown[]): unknown[] | undefined {
      if (isSideTurn(messages) || isHandoffPrompt(messages)) return undefined;
      let result: unknown[] | undefined;
      for (const [id, context] of saved) {
        const current = result ?? messages;
        const first = current.findIndex((message) => messageId(message) === id);
        if (first !== -1) {
          if (current.some((message, index) => index > first && messageId(message) === id)) {
            result = current.filter((message, index) => index <= first || messageId(message) !== id);
          }
          continue;
        }
        // Context-hook additions are not transcript messages. Keep their first insertion point
        // while its anchor survives, so a later request retains the earlier request as its prefix.
        let after = context.after === undefined ? -1 : current.findIndex((message) => anchorKey(message) === context.after);
        if (after === -1) {
          after = current.findLastIndex((message) => !isPerRequestMessage(message) || messageId(message) !== undefined);
          context.after = after === -1 ? undefined : anchorKey(current[after]);
        }
        result = [...current.slice(0, after + 1), context.message, ...current.slice(after + 1)];
      }
      return result;
    },
  };
}
