import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import {
  DROPPED_KEYS_FORMAT,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import { z } from "zod";
import { entryTime } from "./session-records";

export const COMMAND_RECEIPT_ENTRY = "envoy-dispatch-command-receipt";

const address = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
});
const markedReceipt = address.extend({
  // The session stored this outcome after Dispatch confirmed the accept.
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

/** The receipt `entry` holds when it is a `COMMAND_RECEIPT_ENTRY` whose data parses, else
 *  undefined: the one reading of a receipt, which `commandReceipts` and `commandReceiptsReducer`
 *  share. */
function commandReceiptOf(entry: unknown): CommandReceipt | undefined {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (!("type" in entry) || entry.type !== "custom") return undefined;
  if (!("customType" in entry) || entry.customType !== COMMAND_RECEIPT_ENTRY) return undefined;
  if (!("data" in entry)) return undefined;
  const read = receipt.safeParse(entry.data);
  return read.success ? read.data : undefined;
}

export function commandReceipts(entries: readonly unknown[], session: string) {
  const receipts = new Map<string, CommandReceipt>();
  for (const entry of entries) {
    const mark = commandReceiptOf(entry);
    // Forks copy custom entries, not authority to act for their parent.
    if (mark === undefined || mark.session_id !== session) continue;
    const key = handledAttemptKey(mark.message_id, mark.attempt);
    receipts.set(key, mark);
  }
  return receipts;
}

/** What a read of command receipts asks: the session the receipts must be for, and the
 *  `message_id#attempt` keys of the frames it checks. */
export interface ReceiptsQuery {
  readonly session: string;
  readonly keys: readonly string[];
}

interface ReceiptsState {
  receipts: [session: string, key: string, receipt: CommandReceipt, at: number | null][];
  dropped: string;
}

/** The filter key of the session and attempt whose receipt a bound dropped. */
const droppedReceipt = (session: string, key: string) => `${session}\n${key}`;

/**
 * The newest receipt of each key a query names, of the session it names, on every branch, at any
 * age (`commandReceipts`): a fork's transcript holds its parent's receipts, which give it no
 * authority, and a reducer's step knows no session. A record's state keeps the receipts whose
 * newest entry is of the 72 hours before its build (`DELIVERY_DUPLICATE_WINDOW_MS`, the stream's
 * redelivery window) and a filter of the session and key of each it drops: a query of a key it
 * holds no receipt for, and may have dropped, throws the fence, so no receipt expires.
 */
export function commandReceiptsReducer(
  fence: HistoryFence
): SessionReducer<ReceiptsState, Map<string, CommandReceipt>, ReceiptsQuery> {
  return {
    id: "pi-envoy.command-receipts",
    version: 1,
    scope: "file",
    retains: `each session's newest receipt of each command attempt of every branch written in the 72 hours before the record, and ${DROPPED_KEYS_FORMAT} of the older session and attempt keys`,
    init: () => ({ receipts: [], dropped: "" }),
    step(state, entry) {
      const mark = commandReceiptOf(entry);
      if (mark === undefined) return;
      const key = handledAttemptKey(mark.message_id, mark.attempt);
      const row: ReceiptsState["receipts"][number] = [mark.session_id, key, mark, entryTime(entry)];
      const index = state.receipts.findIndex(
        ([session, held]) => session === mark.session_id && held === key
      );
      if (index === -1) state.receipts.push(row);
      else state.receipts[index] = row;
    },
    bound(state, builtAt) {
      const after = builtAt - DELIVERY_DUPLICATE_WINDOW_MS;
      const dropped: string[] = [];
      const receipts = state.receipts.filter(([session, key, , at]) => {
        if (at === null || at > after) return true;
        dropped.push(droppedReceipt(session, key));
        return false;
      });
      return { receipts, dropped: withDropped(state.dropped, dropped) };
    },
    read(state, _now, query) {
      const found = new Map<string, CommandReceipt>();
      for (const key of query.keys) {
        const row = state.receipts.find(
          ([session, held]) => session === query.session && held === key
        );
        if (row !== undefined) found.set(key, row[2]);
        else if (mayHaveDropped(state.dropped, droppedReceipt(query.session, key))) {
          throw fence(`read pi-envoy.command-receipts (the receipt of ${key} before its 72 hours)`);
        }
      }
      return found;
    },
    validate: (state): state is ReceiptsState =>
      typeof state === "object" &&
      state !== null &&
      "receipts" in state &&
      Array.isArray(state.receipts) &&
      state.receipts.every(
        (row: unknown) =>
          Array.isArray(row) &&
          typeof row[0] === "string" &&
          typeof row[1] === "string" &&
          receipt.safeParse(row[2]).success &&
          (row[3] === null || typeof row[3] === "number")
      ) &&
      "dropped" in state &&
      isDroppedKeys(state.dropped),
  };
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
