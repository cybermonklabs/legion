import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { isMainThread } from "node:worker_threads";

const CONFIRMS = "flushSyncThenConfirm";
const REPLACED = Symbol.for("host-records-thread-hold");

type Entry = Record<string, unknown>;
interface Saves {
  getSessionId(): string;
  getSessionFile(): string | undefined;
  getBranch(): readonly Entry[];
}
interface Context {
  readonly sessionManager: Saves;
}
type Confirm = (this: Saves) => Promise<void> | undefined;
interface ExtensionApi {
  on(event: "session_start", handler: (event: unknown, context: Context) => void): void;
  on(event: "message_end", handler: (event: { message: Entry }, context: Context) => void): void;
  on(event: "session_shutdown", handler: (event: unknown, context: Context) => void): void;
}
/** One confirmation to hold: the first of this session that comes once an entry holds all of `parts`. */
interface Target {
  readonly id: string;
  readonly session: string;
  readonly parts: readonly string[];
}

/** Notes the thread and the life of each conversation, and holds one confirmation of a save. Writes no journal entry. */
export default function threadHold(pi: ExtensionApi): void {
  const evidence = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  if (evidence === undefined) throw new Error("LEGION_HOST_RECORDS_PROOF_DIR names no directory");
  const target = (): Target | undefined => {
    try {
      return JSON.parse(readFileSync(join(evidence, "thread-hold"), "utf8")) as Target;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
      throw error;
    }
  };
  const note = (step: string, session: string, extra: Entry = {}): void =>
    appendFileSync(
      join(evidence, "thread-hold.jsonl"),
      `${JSON.stringify({ at: Date.now(), pid: process.pid, isMain: isMainThread, step, session, ...extra })}\n`
    );
  pi.on("message_end", ({ message }, { sessionManager }) => {
    if (message.customType === "envoy-message") note("message", sessionManager.getSessionId(), { message });
  });
  // This extension loads before the plugin, so the row stands before the plugin's own close of the session begins.
  pi.on("session_shutdown", (_event, { sessionManager }) => {
    note("closed", sessionManager.getSessionId());
  });
  pi.on("session_start", (_event, { sessionManager }) => {
    const session = sessionManager.getSessionId();
    let holder: object | null = sessionManager;
    while (holder !== null && !Object.hasOwn(holder, CONFIRMS)) holder = Object.getPrototypeOf(holder);
    const confirm: unknown = holder === null ? undefined : Reflect.get(holder, CONFIRMS);
    if (holder === null || typeof confirm !== "function") {
      note("no-function", session);
      return;
    }
    if (!Object.hasOwn(confirm, REPLACED)) {
      const real = confirm as Confirm;
      const used = new Set<string>();
      const replacement: Confirm = function () {
        const held = target();
        const session = this.getSessionId();
        if (
          held === undefined ||
          held.session !== session ||
          used.has(held.id) ||
          !this.getBranch().some((entry) => {
            const said = JSON.stringify(entry);
            return held.parts.every((part) => said.includes(part));
          })
        )
          return real.call(this);
        used.add(held.id);
        note("held", session, { id: held.id });
        return (async () => {
          while (target()?.id === held.id) await Bun.sleep(25);
          note("let-go", session, { id: held.id });
          await real.call(this);
          note("confirmed", session, { id: held.id });
        })();
      };
      Object.defineProperty(replacement, REPLACED, { value: true });
      Object.defineProperty(holder, CONFIRMS, { value: replacement, configurable: true, writable: true });
    }
    note("opened", session, { path: sessionManager.getSessionFile() });
  });
}
