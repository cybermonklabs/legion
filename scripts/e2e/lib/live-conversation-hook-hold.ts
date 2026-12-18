import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  type TranscriptRow,
  text,
  waitFor,
} from "./live-conversation-runtime";

/**
 * The deliveries in a Codex session's inbox directory (`<PLUGIN_DATA>/codex-inbox/<thread>`):
 * those still waiting for the running turn's PostToolUse hook (`waiting`), or those a hook took
 * (`taken`), as `codex-inbox.ts` in packages/claude-envoy/src/codex lays them out.
 */
export async function inboxItems(directory: string, state: "waiting" | "taken"): Promise<Fields[]> {
  const items: Fields[] = [];
  for await (const name of new Bun.Glob(`${state}/*.json`).scan(directory)) {
    const raw = await readFile(join(directory, name), "utf8").catch(
      (error: NodeJS.ErrnoException) => {
        // Taken by the hook or a sweep meanwhile.
        if (error.code === "ENOENT") return undefined;
        throw error;
      }
    );
    if (raw !== undefined) items.push(fields(JSON.parse(raw)));
  }
  return items;
}

/**
 * The shell command a Codex turn runs as a tool call that stays open until the driver writes
 * `gate`. Codex runs a call's PostToolUse hook only once the call returns, so whatever waits in the
 * inbox by then goes to that one hook.
 */
export function heldCommand(gate: string): string {
  if (gate.includes("'")) throw new Error("The gate's path must hold no single quote");
  return `while [ ! -e '${gate}' ]; do sleep 0.2; done`;
}

/** The parts of rollout row `row` that Codex marks as a hook's `additionalContext`. */
function hookContextParts(row: TranscriptRow): Fields[] {
  const payload = fields(row.payload);
  if (row.type !== "response_item" || payload.role !== "developer") return [];
  const kinds = fields(payload.internal_chat_message_metadata_passthrough).content_item_kinds;
  if (!Array.isArray(kinds)) return [];
  return blocks(payload.content).filter((_, index) => kinds[index] === "hooks.additional_context");
}

/** What `holdForOneHook` saw of the one hook context that carried both deliveries. */
export type OneHookContext = {
  /** The held tool call: its rollout line and call id. */
  call: { line: number; callId: string };
  /** The card's and the person's inbox items as they waited when the driver wrote the gate. */
  held: Fields[];
  /** The rollout row of the hook context that carried both. */
  context: TranscriptRow;
};

/**
 * Holds an agent's card and a person's message in a Codex session's inbox until one PostToolUse
 * hook takes both, so that one hook context carries both (c-sender-origin step 6). The running
 * turn's tool call is `heldCommand(gate)`. Once the session's rollout (`rollout`) holds that call,
 * `deliver` makes the two deliveries and names them: the card by its listener event id, the
 * person's message by its Dispatch message id. Only once both wait in the inbox (`inbox`) does
 * this write `gate`, which ends the call, and the first hook context after the call's output must
 * carry each delivery's words, which the hook took. Throws where a tool call of the turn returned
 * after the held call began and before both waited, since its hook could take one alone, and where
 * that context does not carry both.
 */
export async function holdForOneHook({
  inbox,
  rollout,
  gate,
  deliver,
  signal,
}: {
  inbox: string;
  rollout: string;
  gate: string;
  deliver: () => Promise<{ eventId: string; dispatchMessageId: string }>;
  signal: AbortSignal;
}): Promise<OneHookContext> {
  const journal = new Journal(rollout);
  const payloadOf = (row: TranscriptRow) =>
    row.type === "response_item" ? fields(row.payload) : {};
  const call = await waitFor(
    "the turn's tool call that waits for the gate",
    async () => {
      const row = (await journal.read()).find((row) => {
        const payload = payloadOf(row);
        return payload.type === "function_call" && text(payload.arguments).includes(gate);
      });
      return row && { line: row.line, callId: text(payloadOf(row).call_id) };
    },
    120000,
    signal
  );
  const returned = (rows: readonly TranscriptRow[]) =>
    rows.some((row) => row.line > call.line && payloadOf(row).type === "function_call_output");
  const { eventId, dispatchMessageId } = await deliver();
  const held = await waitFor(
    "the card and the person's message waiting in the inbox",
    async () => {
      const waiting = await inboxItems(inbox, "waiting");
      // Read after the inbox: no call had returned when both were seen waiting, so no hook ran.
      if (returned(await journal.read())) {
        throw new Error(
          "A tool call of the turn returned before both deliveries waited in the inbox"
        );
      }
      const card = waiting.find((item) => item.eventId === eventId);
      const message = waiting.find((item) => item.dispatchMessageId === dispatchMessageId);
      return card && message ? [card, message] : undefined;
    },
    30000,
    signal
  );
  await writeFile(gate, "");
  const context = await waitFor(
    "the hook context after the held call",
    async () => {
      const rows = await journal.read();
      const output = rows.find(
        (row) =>
          row.line > call.line &&
          payloadOf(row).type === "function_call_output" &&
          text(payloadOf(row).call_id) === call.callId
      );
      return output && rows.find((row) => row.line > output.line && hookContextParts(row).length);
    },
    60000,
    signal
  );
  const words = hookContextParts(context).map((part) => text(part.text));
  const taken = await inboxItems(inbox, "taken");
  const carried = held.filter((item) => words.some((said) => said.includes(text(item.content))));
  const took = held.filter((item) =>
    taken.some(
      (one) =>
        one.eventId === item.eventId &&
        one.dispatchMessageId === item.dispatchMessageId &&
        one.content === item.content
    )
  );
  if (carried.length !== held.length || took.length !== held.length) {
    throw new Error(
      `One hook context did not carry both deliveries: the context at line ${context.line} holds the words of ${carried.length} of ${held.length}, and the hook took ${took.length} of them`
    );
  }
  return { call, held, context };
}
