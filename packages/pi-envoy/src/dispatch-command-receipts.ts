import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import { handledAttemptKey, slashCommandFrom } from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";
import { sweepAt } from "./duplicate-window";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

const address = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
  host_records: z.literal(true).optional(),
});
const markedReceipt = address.extend({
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

type PendingReceipt = Extract<CommandReceipt, { state: "pending" }>;
export type OlderCommandReceipt =
  | Exclude<CommandReceipt, PendingReceipt>
  | (Omit<PendingReceipt, "body" | "mode"> & { readonly slash: boolean });

interface JournalReceipt {
  readonly key: string;
  readonly mark: CommandReceipt;
  readonly entry: object;
}

function* journalReceipts(entries: readonly unknown[], session: string): Generator<JournalReceipt> {
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (!("type" in entry) || entry.type !== "custom") continue;
    if (!("customType" in entry) || entry.customType !== COMMAND_RECEIPT_ENTRY) continue;
    if (!("data" in entry)) continue;
    const read = receipt.safeParse(entry.data);
    if (!read.success || read.data.session_id !== session) continue;
    const mark = read.data;
    yield { key: handledAttemptKey(mark.message_id, mark.attempt), mark, entry };
  }
}

export function commandReceipts(entries: readonly unknown[], session: string) {
  const receipts = new Map<string, CommandReceipt>();
  for (const { key, mark } of journalReceipts(entries, session)) receipts.set(key, mark);
  return receipts;
}

type HeldReceipts = Map<string, { readonly until: number; readonly receipt: OlderCommandReceipt }>;

function forgetReceipts(receipts: HeldReceipts): void {
  const elapsed = performance.now();
  for (const [key, { until }] of receipts) {
    if (until > elapsed) break;
    receipts.delete(key);
  }
}

function sweepReceipts(receipts: HeldReceipts): void {
  forgetReceipts(receipts);
  const next = receipts.values().next();
  if (next.done !== true) sweepAt(receipts, next.value.until, sweepReceipts);
}

export function olderCommandReceipts(
  entries: readonly unknown[],
  session: string,
  now = Date.now()
): Pick<ReadonlyMap<string, OlderCommandReceipt>, "get" | "size"> {
  const restoredAt = performance.now();
  const current: HeldReceipts = new Map();
  for (const { key, mark, entry } of journalReceipts(entries, session)) {
    const written =
      "timestamp" in entry && typeof entry.timestamp === "string"
        ? Date.parse(entry.timestamp)
        : Number.NaN;
    const age = Number.isFinite(written) ? Math.max(0, now - written) : 0;
    if (mark.host_records === true || age >= DELIVERY_DUPLICATE_WINDOW_MS) {
      current.delete(key);
      continue;
    }
    let kept: OlderCommandReceipt;
    if (mark.state === "pending") {
      const { body, mode: _mode, ...address } = mark;
      kept = { ...address, slash: slashCommandFrom(body) !== undefined };
    } else {
      kept = mark;
    }
    const detached = JSON.parse(JSON.stringify(kept)) as OlderCommandReceipt;
    current.set(handledAttemptKey(detached.message_id, detached.attempt), {
      receipt: detached,
      until: restoredAt + DELIVERY_DUPLICATE_WINDOW_MS - age,
    });
  }
  const receipts: HeldReceipts = new Map([...current].sort(([, a], [, b]) => a.until - b.until));
  sweepReceipts(receipts);
  return {
    get size() {
      forgetReceipts(receipts);
      return receipts.size;
    },
    get(key) {
      forgetReceipts(receipts);
      return receipts.get(key)?.receipt;
    },
  };
}

export function startedReceipt(address: CommandAddress, kind: "shell" | "slash"): CommandReceipt {
  return { ...address, state: kind === "shell" ? "shell-launching" : "spent", host_records: true };
}

const lateReceipt = markedReceipt.extend({
  state: z.enum(["refuse", "spent", "answered", "shell-too-late"]),
});

function lateReceiptFile(env: NodeJS.ProcessEnv, address: CommandAddress): string {
  const key = handledAttemptKey(address.message_id, address.attempt);
  const name = createHash("sha256").update(key).digest("hex");
  return join(sessionDirectory(env, address.session_id), "late-command-receipts", name);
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
