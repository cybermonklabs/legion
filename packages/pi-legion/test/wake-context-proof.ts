import { appendFileSync, chmodSync, copyFileSync, readFileSync, renameSync } from "node:fs";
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
    // The pin hands extensions its live SessionManager under a narrower readonly type. Only the
    // proof's disposable transcript changes, and the host's real file writer meets the refusal.
    const manager = context.sessionManager as Omit<SessionContext["sessionManager"], "ensureOnDisk"> & {
      ensureOnDisk: () => Promise<void>;
      appendCustomEntry: (customType: string, data?: unknown) => string;
      flush: () => Promise<void>;
    };
    const append = manager.appendCustomEntry.bind(manager);
    const ensure = manager.ensureOnDisk.bind(manager);
    const flush = manager.flush.bind(manager);
    let faultId: string | undefined;
    manager.appendCustomEntry = (customType, data) => {
      const control = Control.parse(JSON.parse(readFileSync(process.env.LEGION_WAKE_PROOF_CONTROL ?? "", "utf8")));
      const row = customType === "legion-wake-context" ? LegionWakeContext.parse(data) : undefined;
      if (row !== undefined && row.id === control.failId && faultId === undefined) {
        const file = manager.getSessionFile();
        if (file === undefined) throw new Error("the proof cannot fault an unpersisted session");
        const replacement = `${file}.read-only`;
        copyFileSync(file, replacement);
        chmodSync(replacement, 0o400);
        // A new inode makes the host's writer reopen the path before it appends.
        renameSync(replacement, file);
        chmodSync(path.dirname(file), 0o500);
        faultId = row.id;
        record({ kind: "journal-fault-armed", id: faultId });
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
    manager.flush = async () => {
      try { await flush(); }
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
