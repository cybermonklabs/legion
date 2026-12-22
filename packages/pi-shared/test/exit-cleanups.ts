// A `bun test` process runs many rows in one global, every file of a command too unless it
// isolates them, and ends without running the `exit` listeners its files add. So an exit-owned
// process resource (`processResources` of `../src/process-resources.ts`) that a row leaves to the
// exit outlives the row and the run: a later evaluation finds it and makes and registers nothing,
// and its files stay on disk. A row that makes one records the exit callbacks it registers and
// runs them itself.
import { spyOn } from "bun:test";
import { postmortem } from "@oh-my-pi/pi-utils";

/** Whether a `postmortem.register` id is one `processResources` registers: it registers under the
 *  resource's id once it has stored the resource on globalThis under `Symbol.for` of that id. */
export function processResource(id: string): boolean {
  return Reflect.get(globalThis, Symbol.for(id)) !== undefined;
}

/** One recorded `postmortem.register` call. */
export interface CleanupRegistration {
  readonly callback: Parameters<typeof postmortem.register>[1];
  readonly cancel: () => void;
}

/** The exit callbacks recorded since `cleanupRegistrations` began, in registration order. */
export interface CleanupRegistrations {
  readonly registrations: readonly CleanupRegistration[];
  /** Stops recording, runs each recorded callback as the exit runs it, and cancels it. */
  close(): Promise<void>;
}

/** Records each `postmortem.register` call whose id `records` accepts, every call by default,
 *  until `close`. */
export function cleanupRegistrations(
  records: (id: string) => boolean = () => true
): CleanupRegistrations {
  const registrations: CleanupRegistration[] = [];
  const register = postmortem.register;
  const observation = spyOn(postmortem, "register").mockImplementation((id, callback, options) => {
    const cancel = register(id, callback, options);
    if (records(id)) registrations.push({ callback, cancel });
    return cancel;
  });
  return {
    registrations,
    async close() {
      observation.mockRestore();
      for (const { callback, cancel } of registrations) {
        await callback("exit" as Parameters<typeof callback>[0]);
        cancel();
      }
    },
  };
}
