import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

const address = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
});
const lateReceipt = address.extend({ state: z.enum(["refuse", "spent"]) });
const receipt = z.union([
  address.extend({
    state: z.literal("pending"),
    body: z.string(),
    mode: z.enum(["aside", "steer"]),
  }),
  lateReceipt,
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
    receipts.set(handledAttemptKey(read.data.message_id, read.data.attempt), read.data);
  }
  return receipts;
}

// If Dispatch answers after Pi leaves, only a refusal is possible. Its marker cannot be appended
// to the closed transcript. Keep it in that recipient's private state directory instead; this
// file cannot authorize execution and never holds command text.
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
