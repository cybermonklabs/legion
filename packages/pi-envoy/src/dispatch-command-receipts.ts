import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";
import { shellCommandFrom } from "./typed-shell";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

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
  ]),
});
const receipt = z.union([
  address.extend({
    state: z.literal("pending"),
    body: z.string(),
    mode: z.enum(["aside", "steer"]),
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
    const previous = receipts.get(key);
    // Older Pi versions wrote "spent" before running or refusing a shell command. Only a
    // preceding pending shell receipt identifies that case, and it does not prove launch.
    if (
      mark.state === "spent" &&
      previous?.state === "pending" &&
      shellCommandFrom(previous.body) !== undefined
    ) {
      receipts.set(key, { ...mark, state: "shell-launching" });
    } else {
      receipts.set(key, mark);
    }
  }
  return receipts;
}

const lateReceipt = markedReceipt.extend({ state: z.enum(["refuse", "spent", "answered"]) });

// A refusal or an answer can reach Dispatch after Pi leaves its session. Keep the marker in
// that recipient's private state directory if its transcript is closed. The marker cannot
// authorize execution and never holds command text.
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
