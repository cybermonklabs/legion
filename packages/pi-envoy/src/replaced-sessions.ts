import { lazySchema } from "@legion/contracts/lazy-schema";
import { lastCustomEntry } from "@legion/pi-shared/custom-entry";
import { z } from "zod";

export const REPLACED_SESSIONS_ENTRY = "envoy-replaced-sessions";

const ReplacedSessionsSchema = /* @__PURE__ */ lazySchema("ReplacedSessionsSchema", () =>
  z.object({ session_id: z.string(), replaced: z.array(z.string()) })
);

export type ReplacedSessions = z.infer<typeof ReplacedSessionsSchema>;

export function replacedSessionsIn(
  entries: readonly unknown[],
  sessionID: string
): readonly string[] {
  const note = lastCustomEntry(
    entries,
    REPLACED_SESSIONS_ENTRY,
    (data) => ReplacedSessionsSchema.safeParse(data).data
  );
  return note?.session_id === sessionID ? note.replaced : [];
}
