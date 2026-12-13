import { appendFileSync, chmodSync, closeSync, readdirSync, readFileSync, readlinkSync } from "node:fs";
import path from "node:path";
import { LegionWakeContext } from "@legion/contracts/legion-api";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { z } from "zod";

const Control = z.object({ failId: z.string().optional() });

export default function wakeContextProof(pi: PiApi): void {
  const record = (data: unknown) => appendFileSync(
    process.env.LEGION_WAKE_PROOF_RECORD ?? "",
    `${JSON.stringify(data)}\n`
  );
  pi.on("session_start", async (_event, context) => {
    // The pin gives extensions the real SessionManager, typed read-only. Fault only this
    // disposable session's storage, below the public extension journaling API.
    const manager = context.sessionManager as Omit<SessionContext["sessionManager"], "ensureOnDisk"> & {
      ensureOnDisk: () => Promise<void>;
      appendCustomEntry: (customType: string, data?: unknown) => string;
    };
    const append = manager.appendCustomEntry.bind(manager);
    const ensure = manager.ensureOnDisk.bind(manager);
    let faultId: string | undefined;
    manager.appendCustomEntry = (customType, data) => {
      const control = Control.parse(JSON.parse(readFileSync(process.env.LEGION_WAKE_PROOF_CONTROL ?? "", "utf8")));
      const row = customType === "legion-wake-context" ? LegionWakeContext.parse(data) : undefined;
      if (row !== undefined && row.id === control.failId && faultId === undefined) {
        const file = manager.getSessionFile();
        if (file === undefined) throw new Error("the proof cannot fault an unpersisted session");
        chmodSync(file, 0o400);
        chmodSync(path.dirname(file), 0o500);
        const closed: number[] = [];
        // A writer with an already-open descriptor bypasses a chmod. Close this session's
        // descriptors too, so both append and the host's atomic-rewrite repair must fail.
        for (const name of readdirSync("/proc/self/fd")) {
          let target: string;
          try { target = readlinkSync(`/proc/self/fd/${name}`); }
          catch (error) {
            if (typeof error === "object" && error !== null && "code" in error && error.code === "ENOENT") continue;
            throw error;
          }
          if (target !== file) continue;
          const descriptor = Number(name);
          closeSync(descriptor);
          closed.push(descriptor);
        }
        faultId = row.id;
        record({ kind: "journal-fault-armed", id: faultId, closed });
      }
      try {
        const entry = append(customType, data);
        if (row !== undefined) record({ kind: "journal-appended", id: row.id, entry });
        return entry;
      } catch (error) {
        if (faultId !== undefined) record({ kind: "journal-failed", id: faultId, error: String(error) });
        throw error;
      }
    };
    manager.ensureOnDisk = async () => {
      try { await ensure(); }
      catch (error) {
        if (faultId !== undefined) record({ kind: "journal-failed", id: faultId, error: String(error) });
        throw error;
      }
    };
    record({ kind: "started", sessionId: manager.getSessionId() });
  });
  pi.on("before_agent_start", async (_event, context) => {
    record({ kind: "before-agent-start", branch: context.sessionManager.getBranch?.() });
  });
  pi.on("agent_start", async () => {
    record({ kind: "agent-start", turnId: crypto.randomUUID() });
  });
  pi.registerCommand("wake-proof-zone", {
    description: "Move the proof session's local date without a model request.",
    handler: async () => {
      process.env.TZ = "Etc/GMT-14";
      record({ kind: "zone-changed" });
    },
  });
}
