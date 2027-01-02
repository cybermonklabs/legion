import { lazySchema } from "@legion/contracts/lazy-schema";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

const address = /* @__PURE__ */ lazySchema("address", () =>
  z.object({
    session_id: z.string().min(1),
    message_id: z.string().min(1),
    attempt: z.number().int().positive(),
    host_records: z.literal(true).optional(),
  })
);
const receipt = /* @__PURE__ */ lazySchema("receipt", () =>
  z.union([
    address.extend({
      state: z.literal("pending"),
      body: z.string(),
      mode: z.enum(["aside", "steer"]),
      confirmed_at_ms: z.number().int().nonnegative(),
    }),
    address.extend({
      command_outcome: z.enum(["not_sent", "refused"]).optional(),
      state: z.enum([
        "refuse",
        "spent",
        "answered",
        "shell-launching",
        "shell-started",
        "shell-refused",
        "shell-too-late",
      ]),
    }),
  ])
);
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
    if (!read.success || read.data.session_id !== session) continue;
    const mark = read.data;
    const key = handledAttemptKey(mark.message_id, mark.attempt);
    receipts.set(key, mark);
  }
  return receipts;
}
