// Negative ordering control only. Loaded before the driver and real plugins. Its first genuine
// startup hook reads scalar host metadata, never an older entry or a stored reducer state.
import { appendFileSync } from "node:fs";
import type { PiApi, SessionReducer } from "@legion/pi-shared/pi-types";

interface EntryCount {
  entries: number;
}
const entryCount: SessionReducer<EntryCount, number> = {
  id: "fixture.first-startup-probe",
  version: 1,
  scope: "file",
  retains: "the actual file entry count for a valid declaration on the first-hook control",
  init: () => ({ entries: 0 }),
  step: (state) => {
    state.entries++;
  },
  read: (state) => state.entries,
  validate: (state): state is EntryCount =>
    typeof state === "object" &&
    state !== null &&
    Number.isSafeInteger(Reflect.get(state, "entries")),
};

export default function firstStartupProbe(pi: PiApi) {
  const output = process.env.OMP_TEST_RESUME_ADMISSION_PROBE;
  if (!output) throw new Error("OMP_TEST_RESUME_ADMISSION_PROBE must name an owned output file");
  if (!pi.registerSessionReducer) throw new Error("the actual host must support session reducers");
  pi.registerSessionReducer(entryCount);
  pi.on("session_start", async (_event, ctx) => {
    if (!ctx.sessionManager.isHistoryLoaded)
      throw new Error("the actual host must expose partial-history state");
    appendFileSync(
      output,
      `${JSON.stringify({
        phase: "first-session-start",
        sessionId: ctx.sessionManager.getSessionId(),
        loaded: ctx.sessionManager.isHistoryLoaded(),
      })}\n`
    );
  });
}
