import { appendFileSync, readFileSync } from "node:fs";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";

export default function wakeContextProof(pi: PiApi): void {
  const record = (data: unknown) => appendFileSync(
    process.env.LEGION_WAKE_PROOF_RECORD ?? "",
    `${JSON.stringify(data)}\n`
  );
  pi.on("session_start", async (_event, context) => {
    const manager = context.sessionManager as SessionContext["sessionManager"] & {
      appendCustomEntry: (customType: string, data?: unknown) => string;
    };
    const append = manager.appendCustomEntry.bind(manager);
    manager.appendCustomEntry = (customType, data) => {
      const fault = JSON.parse(readFileSync(process.env.LEGION_WAKE_PROOF_CONTROL ?? "", "utf8"));
      const id = (data as { id?: unknown } | undefined)?.id;
      if (customType === "legion-wake-context" && id === fault.failId) {
        record({ kind: "journal-failed", id });
        throw new Error("injected transcript journal write failure");
      }
      const entry = append(customType, data);
      if (customType === "legion-wake-context") record({ kind: "journal-appended", id, entry });
      return entry;
    };
    record({ kind: "started", sessionId: manager.getSessionId() });
  });
  pi.on("before_agent_start", async (_event, context) => {
    record({
      kind: "before-agent-start",
      branch: context.sessionManager.getBranch?.(),
    });
  });
  pi.on("agent_start", async () => {
    record({ kind: "agent-start", turnId: crypto.randomUUID() });
  });
  pi.registerCommand("wake-proof-zone", {
    description: "Move the proof session's local date without a model request.",
    handler: async () => { process.env.TZ = "Etc/GMT-14"; },
  });
}
