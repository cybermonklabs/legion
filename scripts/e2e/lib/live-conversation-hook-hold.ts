import { mkdir, readFile, rename, stat, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  type TranscriptRow,
  text,
  waitFor,
} from "./live-conversation-runtime";

/** Where a delivery stands in a Codex session's inbox directory, `<PLUGIN_DATA>/codex-inbox/
 *  <thread>`, as `codex-inbox.ts` in packages/claude-envoy/src/codex lays it out: waiting for the
 *  running turn's PostToolUse hook, taken by a hook, or handed to `codex queue` at a turn's end. */
type InboxState = "waiting" | "taken" | "queued";

/** Each delivery file in `state` of inbox directory `directory`, by its file name; none where the
 *  plugin has made no such directory yet. */
async function inboxFiles(
  directory: string,
  state: InboxState
): Promise<{ name: string; item: Fields }[]> {
  const files: { name: string; item: Fields }[] = [];
  const made = await stat(directory).then(
    () => true,
    (error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return false;
      throw error;
    }
  );
  if (!made) return files;
  for await (const path of new Bun.Glob(`${state}/*.json`).scan(directory)) {
    const raw = await readFile(join(directory, path), "utf8").catch(
      (error: NodeJS.ErrnoException) => {
        // Taken by the hook or a sweep meanwhile.
        if (error.code === "ENOENT") return undefined;
        throw error;
      }
    );
    if (raw !== undefined) files.push({ name: basename(path), item: fields(JSON.parse(raw)) });
  }
  return files;
}

/** The deliveries in `state` of the Codex session's inbox directory `directory`. */
export async function inboxItems(directory: string, state: InboxState): Promise<Fields[]> {
  return (await inboxFiles(directory, state)).map(({ item }) => item);
}

/**
 * The shell command a Codex turn runs as a tool call that stays open until the driver writes
 * `gate`. Codex runs a call's PostToolUse hook once the call returns, and an `exec_command` returns
 * at its yield, at most 30 s, even while its command runs; whatever waits in the inbox then goes to
 * that one hook.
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

/** How many held calls `holdForOneHook` tries before it reports that none had both deliveries
 *  waiting when it returned. */
export const HOLD_ATTEMPTS = 4;

/** The two deliveries of an attempt: an agent's card, named by its listener event id, and a
 *  person's message, named by its Dispatch message id. */
type Path = "card" | "message";

/**
 * One delivery of an attempt: its id, and in ms from the moment the rollout held the attempt's
 * call, when it started and when its item was first seen in the inbox (in `waiting/`, or already
 * in `taken/` or `queued/`), where it was.
 */
export type HoldDelivery = { id: string; started: number; arrived?: number };

/**
 * One attempt of `holdForOneHook`: its gate, its held call, the order its deliveries started in,
 * each delivery, and in ms from the call's row, when a tool call of the turn returned before both
 * deliveries waited (`returned`), where one did. `reached`: both waited before any returned.
 */
export type HoldAttempt = {
  gate: string;
  call: { line: number; callId: string };
  order: Path[];
  card: HoldDelivery;
  message: HoldDelivery;
  returned?: number;
  reached: boolean;
};

/**
 * What `holdForOneHook` found. `one context`: an attempt had both deliveries waiting before its
 * call returned, and the hook context Codex recorded for that call carried both. `split`: an
 * attempt had both waiting, and that context did not carry both, or the hook did not take both:
 * the defect. `not reached`: no attempt had both waiting before its call returned, which proves
 * neither.
 */
export type OneHook =
  | {
      verdict: "one context" | "split";
      attempts: HoldAttempt[];
      /** The card's and the person's inbox items as they waited when the gate was written. */
      held: Fields[];
      /** The call's hook context, which Codex records inside the call's dispatch, before its
       *  output row, where the hook wrote one, and how many of `held` it carried and the hook
       *  took. */
      context: TranscriptRow | undefined;
      carried: number;
      took: number;
    }
  | { verdict: "not reached"; attempts: HoldAttempt[] };

const latency = ({ started, arrived }: HoldDelivery) =>
  arrived === undefined ? Number.POSITIVE_INFINITY : arrived - started;

/**
 * Holds an agent's card and a person's message in a Codex session's inbox until one PostToolUse
 * hook takes both (c-sender-origin step 6), on a plugin that puts each delivery in the inbox as it
 * comes. Each attempt asks the running session to run `heldCommand(<gates>/gate-<n>)` as a tool
 * call (`hold`), waits for that call in the session's rollout (`rollout`), and only then starts the
 * two deliveries (`deliver`, each making a new delivery and answering its id), the one that took
 * longer to reach the inbox in the attempt before first. Once both wait in the inbox (`inbox`)
 * while no tool call has returned since the held call began, it writes the gate, and the hook
 * context Codex records for the call before its output row must carry each delivery's words,
 * which the hook took. An attempt whose call returns first, as a held `exec_command` does at its
 * 30 s yield, is not reached: its gate is written, it waits until both deliveries reached the
 * inbox to measure them, and the next attempt starts with a new gate and new deliveries, at most
 * `HOLD_ATTEMPTS`. Each attempt writes its gate whatever stops it, so no held command outlives it.
 * `note` is handed each attempt as it ends, with its ids and timings, so a reading can tell which
 * rows are whose.
 */
export async function holdForOneHook({
  inbox,
  rollout,
  gates,
  hold,
  deliver,
  note,
  signal,
}: {
  inbox: string;
  rollout: string;
  gates: string;
  hold: (gate: string) => Promise<void>;
  deliver: Record<Path, () => Promise<string>>;
  note: (attempt: HoldAttempt) => void;
  signal: AbortSignal;
}): Promise<OneHook> {
  const journal = new Journal(rollout);
  const payloadOf = (row: TranscriptRow) =>
    row.type === "response_item" ? fields(row.payload) : {};
  const attempts: HoldAttempt[] = [];
  for (let number = 1; number <= HOLD_ATTEMPTS; number++) {
    const gate = join(gates, `gate-${number}`);
    const floor = (await journal.read()).length;
    let since = performance.now();
    const at = () => Math.round(performance.now() - since);
    const sent: Partial<Record<Path, HoldDelivery>> = {};
    // The keys of each delivery an inbox item is: a card's by its listener event, a person's
    // message by its Dispatch message, which a message that came as an Envoy event also names.
    const keysOf = (item: Fields) => [
      ...(text(item.eventId) === "" ? [] : [`card ${text(item.eventId)}`]),
      ...(text(item.dispatchMessageId) === "" ? [] : [`message ${text(item.dispatchMessageId)}`]),
    ];
    const keyOf = (path: Path) => `${path} ${sent[path]?.id}`;
    const of = (items: Fields[], path: Path) =>
      sent[path] === undefined ? [] : items.filter((item) => keysOf(item).includes(keyOf(path)));
    const arrivals = new Map<string, number>();
    const arrive = (items: Fields[]) => {
      for (const key of items.flatMap(keysOf)) if (!arrivals.has(key)) arrivals.set(key, at());
    };
    let delivered: Promise<unknown> = Promise.resolve();
    let answered = true;
    let call: { line: number; callId: string };
    let order: Path[];
    let reached: { reached: true; held: Fields[] } | { reached: false; returned: number };
    try {
      await hold(gate);
      call = await waitFor(
        `attempt ${number}'s tool call that waits for its gate`,
        async () => {
          const row = (await journal.read()).find((row) => {
            const payload = payloadOf(row);
            return (
              row.line > floor &&
              payload.type === "function_call" &&
              text(payload.arguments).includes(gate)
            );
          });
          return row && { line: row.line, callId: text(payloadOf(row).call_id) };
        },
        120000,
        signal
      );
      since = performance.now();
      const previous = attempts.at(-1);
      order =
        previous !== undefined && latency(previous.message) > latency(previous.card)
          ? ["message", "card"]
          : ["card", "message"];
      answered = false;
      delivered = Promise.all(
        order.map((path) => {
          const started = at();
          return deliver[path]().then((id) => {
            sent[path] = { id, started };
          });
        })
      );
      // A failed delivery is thrown once the attempt has its gate written.
      delivered.then(
        () => {
          answered = true;
        },
        () => {
          answered = true;
        }
      );
      reached = await waitFor(
        `attempt ${number}'s card and person's message waiting, or a return of its call`,
        async () => {
          const waiting = await inboxItems(inbox, "waiting");
          arrive(waiting);
          arrive(await inboxItems(inbox, "taken"));
          arrive(await inboxItems(inbox, "queued"));
          // Read after the inbox: where no call had returned, no hook has run since both waited.
          const returned = (await journal.read()).some(
            (row) => row.line > call.line && payloadOf(row).type === "function_call_output"
          );
          if (returned) return { reached: false as const, returned: at() };
          const held = [...of(waiting, "card"), ...of(waiting, "message")];
          return of(waiting, "card").length > 0 && of(waiting, "message").length > 0
            ? { reached: true as const, held }
            : undefined;
        },
        60000,
        signal
      );
    } finally {
      await writeFile(gate, "");
    }
    await waitFor(
      `attempt ${number}'s deliveries answering their ids`,
      async () => (answered ? true : undefined),
      60000,
      signal
    );
    await delivered;
    if (!reached.reached) {
      await waitFor(
        `attempt ${number}'s deliveries reaching the inbox`,
        async () => {
          for (const state of ["waiting", "taken", "queued"] as const) {
            arrive(await inboxItems(inbox, state));
          }
          return order.every((path) => arrivals.has(keyOf(path))) ? true : undefined;
        },
        60000,
        signal
      );
    }
    const measured = (path: Path): HoldDelivery => {
      const delivery = sent[path] ?? { id: "", started: 0 };
      const arrived = arrivals.get(keyOf(path));
      return arrived === undefined ? delivery : { ...delivery, arrived };
    };
    const attempt: HoldAttempt = {
      gate,
      call,
      order,
      card: measured("card"),
      message: measured("message"),
      ...(!reached.reached && { returned: reached.returned }),
      reached: reached.reached,
    };
    attempts.push(attempt);
    note(attempt);
    if (!reached.reached) continue;
    const { held } = reached;
    const { context } = await waitFor(
      `attempt ${number}'s call returning`,
      async () => {
        const rows = await journal.read();
        const output = rows.find((row) => {
          const payload = payloadOf(row);
          return (
            row.line > call.line &&
            payload.type === "function_call_output" &&
            text(payload.call_id) === call.callId
          );
        });
        // Codex records the call's PostToolUse hook context inside the call's dispatch, before
        // its output row (`record_additional_contexts` in codex-rs/core/src/tools/registry.rs at
        // rust-v0.171.0).
        return (
          output && {
            context: rows.findLast(
              (row) =>
                row.line > call.line && row.line < output.line && hookContextParts(row).length > 0
            ),
          }
        );
      },
      60000,
      signal
    );
    const words =
      context === undefined ? [] : hookContextParts(context).map((part) => text(part.text));
    const taken = await inboxItems(inbox, "taken");
    const paths = ["card", "message"] as const;
    const carried = paths.filter((path) =>
      of(held, path).some((item) => words.some((said) => said.includes(text(item.content))))
    ).length;
    const took = paths.filter((path) => of(taken, path).length > 0).length;
    return {
      verdict: carried === 2 && took === 2 ? "one context" : "split",
      attempts,
      held,
      context,
      carried,
      took,
    };
  }
  return { verdict: "not reached", attempts };
}

/**
 * Moves out of the inbox's `taken/` into `destination` each file of the two deliveries `ids`
 * names, the card by its listener event id and the person's message by its Dispatch message id,
 * and answers the files' names. Step 6 removes those of its second context this way, so the
 * earlier contexts' files, whatever their words, stay.
 */
export async function removeTaken(
  inbox: string,
  ids: { card: string; message: string },
  destination: string
): Promise<string[]> {
  await mkdir(destination, { recursive: true });
  const moved: string[] = [];
  for (const { name, item } of await inboxFiles(inbox, "taken")) {
    if (item.eventId !== ids.card && item.dispatchMessageId !== ids.message) continue;
    await rename(join(inbox, "taken", name), join(destination, name));
    moved.push(name);
  }
  return moved;
}
