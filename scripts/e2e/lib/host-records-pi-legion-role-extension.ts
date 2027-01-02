import { appendFileSync } from "node:fs";
import { join } from "node:path";

interface Context {
  readonly sessionManager: { getSessionId(): string };
}
interface ExtensionApi {
  on(event: "session_start", handler: (event: unknown, context: Context) => void): void;
}
interface Instance {
  claim(session: string, role: string, context?: Context): Promise<void>;
  sessionID(): string;
}
interface Bridge {
  readonly instances: Instance[];
  readonly managedSessions: Set<string>;
}

/** The listener refuses a role to the next process of the same session for 5 minutes. */
const TRIES = 760;
const INTERFACE = Symbol.for("legion.pi-shared.envoy-plugin-interface");

/** Claims a role for the session at each start by the plugin's own way for Legion's plugin, as `claimEnvoyRole` of packages/pi-shared does. */
export default function legionRole(pi: ExtensionApi): void {
  const { HOST_RECORDS_LEGION_ROLE: role, LEGION_HOST_RECORDS_PROOF_DIR: proof } = process.env;
  if (role === undefined || proof === undefined) throw new Error("The row names no role or no directory");
  const note = (step: string, error?: unknown): void =>
    appendFileSync(
      join(proof, "legion-role.jsonl"),
      `${JSON.stringify({ at: Date.now(), step, ...(error === undefined ? {} : { error: String(error) }) })}\n`
    );
  const claim = async (context: Context): Promise<void> => {
    const session = context.sessionManager.getSessionId();
    for (let tries = 0; tries < TRIES; tries += 1) {
      const bridge: Bridge | undefined = Reflect.get(globalThis, INTERFACE)?.roleClaim;
      const instance = bridge?.instances.findLast((each) => each.sessionID() === session);
      if (bridge !== undefined && instance !== undefined)
        try {
          bridge.managedSessions.add(session);
          await instance.claim(session, role, context);
          note("claimed");
          return;
        } catch (error) {
          note("refused", error);
        }
      await Bun.sleep(500);
    }
    note("gave-up");
  };
  pi.on("session_start", (_event, context) => void claim(context));
}
