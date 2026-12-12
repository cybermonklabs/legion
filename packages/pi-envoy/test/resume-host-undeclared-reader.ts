// Deliberately has no reducer: the real host must complete history before ANY startup hook.
// It reads actual older entries only after the first scalar-only probe has settled.
import { createHash } from "node:crypto";
import { appendFileSync } from "node:fs";
import type { PiApi } from "@legion/pi-shared/pi-types";

export default function undeclaredOlderEntryReader(pi: PiApi) {
  const output = process.env.OMP_TEST_RESUME_OLD_READER;
  if (!output) throw new Error("OMP_TEST_RESUME_OLD_READER must name an owned observation file");
  pi.on("session_start", async (_event, ctx) => {
    if (!ctx.sessionManager.isHistoryLoaded)
      throw new Error("the actual host must expose partial-history state");
    const entries = ctx.sessionManager.getEntries();
    const first = entries.find(
      (entry): entry is Record<string, unknown> =>
        typeof entry === "object" && entry !== null && "type" in entry && entry.type === "message"
    );
    appendFileSync(
      output,
      `${JSON.stringify({
        phase: "old-entry-reader",
        loaded: ctx.sessionManager.isHistoryLoaded(),
        entries: entries.length,
        first: first?.id,
        firstHash: first
          ? createHash("sha256").update(JSON.stringify(first)).digest("hex")
          : undefined,
      })}\n`
    );
  });
}
