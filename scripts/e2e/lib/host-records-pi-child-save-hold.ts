import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";

const CONFIRMS = "flushSyncThenConfirm";
const REPLACED = Symbol.for("host-records-child-save-hold");

type Entry = Record<string, unknown>;
interface Saves {
  getSessionId(): string;
  getBranch(): readonly Entry[];
}
interface Context {
  readonly sessionManager: Saves;
}
type Confirm = (this: Saves) => Promise<void> | undefined;
interface ExtensionApi {
  on(event: "session_start", handler: (event: unknown, context: Context) => void): void;
  on(event: "message_end", handler: (event: { message: Entry }, context: Context) => void): void;
}
interface Target {
  readonly session: string;
  readonly words: string;
}

/** Holds one message's confirmation, not the parent's or another task child's saves. Writes no journal entry. */
export default function childSaveHold(pi: ExtensionApi): void {
  const evidence = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  if (evidence === undefined) throw new Error("LEGION_HOST_RECORDS_PROOF_DIR names no directory");
  const target = (): Target | undefined => {
    try {
      return JSON.parse(readFileSync(join(evidence, "child-save-hold"), "utf8")) as Target;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
      throw error;
    }
  };
  const note = (step: string, session: string, extra: Entry = {}): void =>
    appendFileSync(
      join(evidence, "child-save-hold.jsonl"),
      `${JSON.stringify({ at: Date.now(), pid: process.pid, step, session, ...extra })}\n`
    );
  pi.on("message_end", ({ message }, { sessionManager }) => {
    if (message.customType !== "envoy-message") return;
    note("message-end", sessionManager.getSessionId(), { message });
  });
  pi.on("session_start", (_event, { sessionManager }) => {
    const session = sessionManager.getSessionId();
    let holder: object | null = sessionManager;
    while (holder !== null && !Object.hasOwn(holder, CONFIRMS))
      holder = Object.getPrototypeOf(holder);
    const confirm: unknown = holder === null ? undefined : Reflect.get(holder, CONFIRMS);
    if (holder === null || typeof confirm !== "function") {
      note("no-function", session);
      return;
    }
    if (Object.hasOwn(confirm, REPLACED)) {
      note("installed", session, { reused: true });
      return;
    }
    const real = confirm as Confirm;
    const replacement: Confirm = function () {
      const held = target();
      const session = this.getSessionId();
      if (held === undefined || held.session !== session) return real.call(this);
      const entries = this.getBranch().filter(
        (entry) =>
          entry.type === "custom_message" &&
          entry.customType === "envoy-message" &&
          JSON.stringify(entry.content).includes(held.words)
      );
      if (entries.length === 0) return real.call(this);
      note("asked", session, { words: held.words, entries });
      return (async () => {
        for (;;) {
          const current = target();
          if (current?.session !== session || current.words !== held.words) break;
          await Bun.sleep(25);
        }
        try {
          await real.call(this);
          note("answered", session, { words: held.words });
        } catch (error) {
          note("refused", session, { words: held.words, error: String(error) });
          throw error;
        }
      })();
    };
    Object.defineProperty(replacement, REPLACED, { value: true });
    Object.defineProperty(holder, CONFIRMS, {
      value: replacement,
      configurable: true,
      writable: true,
    });
    note("installed", session);
  });
}
