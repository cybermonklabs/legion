import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import type { CarryRuleDeclaration } from "@legion/pi-shared/carry-rules";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

/**
 * `newest` of the session's own receipts that parse, one per `message_id#attempt`, for 72 hours
 * (`DELIVERY_DUPLICATE_WINDOW_MS`, the Envoy stream's retention): the restore keeps the newest
 * receipt of each attempt the session was sent, on every branch (`commandReceipts`), which a frame
 * naming that attempt is checked against, and only a frame the stream still holds can name it.
 */
export const COMMAND_RECEIPT_CARRY: CarryRuleDeclaration = {
  name: COMMAND_RECEIPT_ENTRY,
  spec: {
    rule: "newest",
    accepts: (entry, context) => {
      const read = receipt.safeParse(entry.data);
      return entry.type === "custom" && read.success && read.data.session_id === context.sessionId;
    },
    key: (entry) => {
      const read = receipt.safeParse(entry.data);
      return read.success ? handledAttemptKey(read.data.message_id, read.data.attempt) : undefined;
    },
    maxAgeMs: DELIVERY_DUPLICATE_WINDOW_MS,
  },
};

const address = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
});
const markedReceipt = address.extend({
  state: z.enum([
    "refuse",
    "spent",
    "answered",
    "shell-launching",
    "shell-started",
    "shell-refused",
    "shell-too-late",
  ]),
});
const receipt = z.union([
  address.extend({
    state: z.literal("pending"),
    body: z.string(),
    mode: z.enum(["aside", "steer"]),
    confirmed_at_ms: z.number().int().nonnegative(),
  }),
  markedReceipt,
]);
export type CommandAddress = z.infer<typeof address>;
export type CommandReceipt = z.infer<typeof receipt>;

export function commandReceipts(entries: readonly unknown[], session: string) {
  const receipts = new Map<string, CommandReceipt>();
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (!("type" in entry) || entry.type !== "custom") continue;
    if (!("customType" in entry) || entry.customType !== COMMAND_RECEIPT_ENTRY) continue;
    if (!("data" in entry)) continue;
    const read = receipt.safeParse(entry.data);
    // Forks copy custom entries, not authority to act for their parent.
    if (!read.success || read.data.session_id !== session) continue;
    const mark = read.data;
    const key = handledAttemptKey(mark.message_id, mark.attempt);
    receipts.set(key, mark);
  }
  return receipts;
}

const lateReceipt = markedReceipt.extend({
  state: z.enum(["refuse", "spent", "answered", "shell-too-late"]),
});

// Moved or expired commands and their answers go to the addressed session's private state,
// even if its transcript is open. Pi also writes spent and answered markers here when their
// transcript is closed. These markers cannot authorize execution and never hold command text.
function lateReceiptFile(env: NodeJS.ProcessEnv, address: CommandAddress): string {
  const key = handledAttemptKey(address.message_id, address.attempt);
  const name = createHash("sha256").update(key).digest("hex");
  return join(sessionDirectory(env, address.session_id), "late-command-receipts", name);
}

export function recordLateCommandReceipt(
  env: NodeJS.ProcessEnv,
  mark: z.infer<typeof lateReceipt>
): void {
  const file = lateReceiptFile(env, mark);
  mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
  writeAtomically(file, `${JSON.stringify(mark)}\n`);
}

export function readLateCommandReceipt(env: NodeJS.ProcessEnv, want: CommandAddress) {
  try {
    const mark = lateReceipt.parse(JSON.parse(readFileSync(lateReceiptFile(env, want), "utf8")));
    if (
      mark.session_id === want.session_id &&
      mark.message_id === want.message_id &&
      mark.attempt === want.attempt
    ) {
      return mark;
    }
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error;
  }
  return undefined;
}
