import { captureCommand } from "../../lib/commands.ts";
import { asObject } from "../../lib/json.ts";

export async function requireDispatchSession(session: string): Promise<void> {
  const result = await captureCommand(["dispatch", "api", "--path", "/auth/whoami"], {
    timeoutMs: 30_000,
  });
  if (result.code !== 0) throw new Error("Could not verify the Dispatch follow-through session");
  const actor = asObject(JSON.parse(result.stdout));
  if (
    actor?.kind !== "agent" ||
    actor.session !== session ||
    !Array.isArray(actor.scopes) ||
    actor.scopes.includes("approve")
  ) {
    throw new Error("Follow-through writes require the proxy's own Dispatch session credential");
  }
}
