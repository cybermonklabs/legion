import { rm } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import type {
  ConversationPage,
  HeldAnswer,
  Row,
  SendBinding,
  SendMode,
  SendWatch,
  StoredSend,
} from "./live-conversation-browser";
import {
  bindingProblems,
  failureStatus,
  type Report,
  sendWatchProblems,
  takePlaceInversions,
} from "./live-conversation-check";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  type Rig,
  type Runtime,
  restartSession,
  rpc as sendRpc,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
  idle as waitIdle,
  within,
} from "./live-conversation-runtime";
import {
  assistant,
  bashCall,
  bashResult,
  custom,
  customBody,
  earlierPresses,
  envoySend,
  exactUserText,
  holdGate,
  includes,
  messageBody,
  only,
  padWhenIdle,
  promptWhenIdle,
  roleOf,
  steeringQueue,
} from "./live-conversation-scenarios";

type Runner = {
  label: "pi" | "cc";
  name: "Oh My Pi" | "Claude Code";
  runtime: Runtime;
  journal: Journal;
  prefix: string;
  owed: { line: number; reply: string }[];
};

function takenRow(runner: Pick<Runner, "label">, row: TranscriptRow, stored: StoredSend): boolean {
  return (
    exactUserText(row, stored.body) &&
    (runner.label === "cc" || fields(row.message).tag === stored.id)
  );
}

export function enteredConversation(
  runner: Pick<Runner, "label">,
  row: TranscriptRow,
  stored: StoredSend
): boolean {
  if (takenRow(runner, row, stored)) return true;
  const card = custom("envoy-message")(row);
  if (card && text(fields(row.details).dispatchMessageId) === stored.id) return true;
  const words = card ? customBody(row) : roleOf(row) === "user" ? messageBody(row) : [];
  return words.join("\n").includes(stored.body);
}

async function rowsAfter(runner: Runner, after: number): Promise<TranscriptRow[]> {
  return only(runner.label, await runner.journal.read(), runner.runtime.id).filter(
    (row) => row.line > after
  );
}

function seenAfter(
  runner: Runner,
  view: ConversationPage,
  after: number,
  label: string,
  test: (row: TranscriptRow) => boolean,
  ms = 120000
): Promise<TranscriptRow> {
  return waitFor(label, async () => (await rowsAfter(runner, after)).find(test), ms, view.signal);
}

function replyAfter(runner: Runner, view: ConversationPage, after: number, marker: string) {
  return seenAfter(
    runner,
    view,
    after,
    `the reply ${marker}`,
    (row) =>
      roleOf(row) === "assistant" &&
      blocks(fields(row.message).content).some(
        (part) => part.type === "text" && text(part.text).includes(marker)
      )
  );
}

type Held = {
  command: string;
  call: TranscriptRow;
  release: () => Promise<void>;
  close: () => Promise<void>;
};

async function holdTurn(
  runner: Runner,
  view: ConversationPage,
  gate: string,
  output: string,
  reply: string
): Promise<Held> {
  const { signal } = view;
  const { path, handle } = await holdGate(join(runner.runtime.home, "cwd"), gate);
  const command = `read -r _ < ./${gate}; printf ${output}`;
  const message =
    runner.label === "pi"
      ? `Call the bash tool once with exact command \`${command}\`. Do not reply before it returns. Then reply ${reply} only.`
      : `Use Bash once in the foreground (run_in_background false) with \`${command}\`. Wait for it to finish, then reply ${reply}. Do not run another tool.`;
  const after = (await runner.journal.read()).length;
  const completion = new AbortController();
  const close = async () => {
    completion.abort();
    await rm(path, { force: true });
    await handle.close().catch(() => {});
  };
  try {
    void sendRpc(
      runner.runtime,
      { message, type: "prompt" },
      "prompt_result",
      AbortSignal.any([signal, completion.signal])
    ).catch(() => undefined);
    const call = await seenAfter(
      runner,
      view,
      after,
      "the held foreground Bash call",
      (row) => bashCall(row, runner.label, command) !== ""
    );
    runner.owed.push({ line: call.line, reply });
    return {
      command,
      call,
      release: () => handle.writeFile("release\n", { signal }),
      close,
    };
  } catch (error) {
    await close();
    throw error;
  }
}

async function piWait(
  runner: Runner,
  oneAtATime: boolean,
  signal: AbortSignal
): Promise<() => Promise<void>> {
  if (runner.label !== "pi") return async () => {};
  const { interruptMode, steeringMode } = await sendRpc(
    runner.runtime,
    { type: "get_state" },
    "response",
    signal
  );
  if (typeof interruptMode !== "string" || typeof steeringMode !== "string") {
    throw new Error("Pi did not report its interrupt and steering modes");
  }
  await sendRpc(runner.runtime, { mode: "wait", type: "set_interrupt_mode" }, "response", signal);
  if (oneAtATime && steeringMode !== "one-at-a-time") {
    await sendRpc(
      runner.runtime,
      { mode: "one-at-a-time", type: "set_steering_mode" },
      "response",
      signal
    );
  }
  return async () => {
    await sendRpc(
      runner.runtime,
      { mode: interruptMode, type: "set_interrupt_mode" },
      "response",
      signal
    );
    if (oneAtATime && steeringMode !== "one-at-a-time") {
      await sendRpc(
        runner.runtime,
        { mode: steeringMode, type: "set_steering_mode" },
        "response",
        signal
      );
    }
  };
}

function piQueued(
  runner: Runner,
  view: ConversationPage,
  label: string,
  holds: (state: Fields) => boolean
): Promise<Fields> {
  return waitFor(
    label,
    async () => {
      const state = await sendRpc(runner.runtime, { type: "get_state" }, "response", view.signal);
      return holds(state) ? state : undefined;
    },
    60000,
    view.signal
  );
}

/** Each id the bridge logs is the one claude-envoy wrote the delivery's inbox line under, which
 *  names neither the Send's Dispatch message nor the card's event (`createInboxNotifier` in
 *  `packages/claude-envoy/src/legion-inbox.ts`). */
export function bridgeWaiting(log: string): string[] {
  return log
    .split("\n")
    .flatMap(
      (line) =>
        /^\[claude-bridge\] Envoy delivery (\S+) waits for the next step$/.exec(line)?.[1] ?? []
    );
}

function bridgeLog(runner: Runner): Promise<string> {
  return Bun.file(runner.runtime.stderr)
    .text()
    .catch(() => "");
}

async function bridgeWaits(runner: Runner): Promise<number> {
  return bridgeWaiting(await bridgeLog(runner)).length;
}

export type PaneHeld = { accepted_as: unknown; accepted_at: string; bridgeWaiting: string[] };

export function paneHolds(log: string, peerLine: string, attempt: Fields): PaneHeld | undefined {
  const waiting = bridgeWaiting(log);
  if (!waiting.includes(peerLine) || typeof attempt.accepted_at !== "string") return undefined;
  return {
    accepted_as: attempt.accepted_as,
    accepted_at: attempt.accepted_at,
    bridgeWaiting: waiting,
  };
}

async function attemptTo(rig: Rig, stored: StoredSend, session: string): Promise<Fields> {
  const url = new URL(`/api/v1/messages/${encodeURIComponent(stored.id)}`, rig.url);
  const answer = await fetch(url, {
    headers: { "X-Dispatch-User": rig.person },
    signal: AbortSignal.timeout(15000),
  });
  if (!answer.ok) throw new Error(`GET message ${stored.id}: HTTP ${answer.status}`);
  const message = fields(fields(await answer.json()).message);
  return blocks(message.deliveries).find((attempt) => attempt.session_id === session) ?? {};
}

type Pressed = {
  stored: StoredSend;
  bound?: { binding: SendBinding; journalAtBinding: number };
  watch: SendWatch;
  failures: string[];
};

async function press(
  view: ConversationPage,
  runner: Runner,
  body: string,
  mode: SendMode,
  baseline: boolean,
  held?: HeldAnswer
): Promise<Pressed> {
  const stored = await view.send(body, "history", { mode, ...(held && { held }) });
  const bound = baseline
    ? undefined
    : await view
        .waitBound(stored.id, held !== undefined)
        .then(async (binding) => ({
          binding,
          journalAtBinding: (await runner.journal.read()).length,
        }))
        .catch((error: unknown) => ({ error }));
  const watch = await view.endSendWatch();
  if (bound !== undefined && "error" in bound) throw bound.error;
  const failures = baseline ? [] : sendWatchProblems(watch, false);
  return { stored, ...(bound && { bound }), watch, failures };
}

type Named = readonly [name: string, matches: (row: Row) => boolean];

const sendRow =
  (stored: StoredSend) =>
  (row: Row): boolean =>
    (row.dispatchTurn ?? row.id) === `dispatch:${stored.id}`;
const replyRow =
  (marker: string) =>
  (row: Row): boolean =>
    row.testId === assistant && row.text.some((part) => part.includes(marker));
const holding =
  (words: string) =>
  (row: Row): boolean =>
    row.testId !== assistant && [row.event.body, ...row.text].some((part) => part?.includes(words));

function piRowIds(row: TranscriptRow): string[] {
  const { role, streamId, tag, timestamp } = fields(row.message);
  if (row.type !== "message" || typeof timestamp !== "number") return [];
  if (role !== "user" && role !== "assistant") return [];
  if (typeof streamId === "string" && streamId !== "") return [streamId];
  if (role === "assistant") return [`a${timestamp}`];
  const id = typeof tag === "string" ? `u${timestamp}:${tag}` : `u${timestamp}`;
  const entry = text(row.id);
  return entry === "" ? [id] : [id, `e:omp:${entry}`];
}
const piRow = (row: TranscriptRow) => {
  const ids = piRowIds(row);
  return (drawn: Row): boolean => ids.includes(drawn.id);
};

async function nativeLines(
  runner: Runner,
  rows: readonly TranscriptRow[]
): Promise<Map<string, number>> {
  const lines = new Map<string, number>();
  const place = (key: string, line: number) =>
    lines.set(key, Math.min(line, lines.get(key) ?? line));
  if (runner.label === "pi") {
    for (const row of rows) {
      for (const key of piRowIds(row)) place(key, row.line);
      const entry = text(row.id);
      if (entry !== "") place(`e:omp:${entry}`, row.line);
      let stored = "";
      if (row.type === "message" && roleOf(row) === "user") stored = text(fields(row.message).tag);
      else if (custom("envoy-message")(row)) stored = text(fields(row.details).dispatchMessageId);
      if (stored !== "") place(`dispatch:${stored}`, row.line);
    }
    return lines;
  }
  const byUuid = new Map<string, number>();
  for (const row of rows) {
    const uuid = text(row.uuid);
    if (uuid === "") continue;
    byUuid.set(uuid, row.line);
    place(`e:${uuid}`, row.line);
    if (row.type === "user") place(`u:${uuid}`, row.line);
    if (row.type !== "assistant") continue;
    place(`a:${uuid}`, row.line);
    const message = text(fields(row.message).id);
    if (message !== "") place(`a:native:${message}`, row.line);
  }
  const { transcript } = runner.runtime;
  const kept = `.${basename(transcript, ".jsonl")}.envoy-stream.jsonl`;
  for (const identity of await new Journal(join(dirname(dirname(transcript)), kept)).read()) {
    const line = byUuid.get(text(identity.uuid));
    if (line === undefined) continue;
    const step = text(identity.stepId);
    const stored = text(identity.dispatchMessageId);
    if (step !== "") place(`a:${step}`, line);
    if (stored !== "") place(`dispatch:${stored}`, line);
  }
  return lines;
}

function inputRow(runner: Runner, row: TranscriptRow): boolean {
  if (runner.label === "pi") {
    return (
      (row.type === "message" && roleOf(row) === "user") ||
      (custom("envoy-message")(row) && text(fields(row.details).dispatchMessageId) !== "")
    );
  }
  return (
    row.type === "user" &&
    row.isMeta !== true &&
    !blocks(fields(row.message).content).some((part) => part.type === "tool_result")
  );
}

async function bindingOrder(
  runner: Runner,
  pressed: Pressed,
  take: number | undefined
): Promise<string[]> {
  if (pressed.bound === undefined) return [];
  const { binding, journalAtBinding } = pressed.bound;
  const rows = await rowsAfter(runner, 0);
  const lines = await nativeLines(runner, rows);
  const after = take ?? Number.POSITIVE_INFINITY;
  const next = rows.find((row) => row.line > after && inputRow(runner, row))?.line ?? null;
  return bindingProblems(
    binding,
    pressed.watch.order,
    { line: take ?? null, next, journalAtBinding },
    (key) => lines.get(key)
  );
}

async function bashAfter(
  runner: Runner,
  view: ConversationPage,
  after: number,
  command: string,
  marker: string
): Promise<{ call: TranscriptRow; result: TranscriptRow }> {
  const call = await seenAfter(
    runner,
    view,
    after,
    `the Bash call ${command}`,
    (row) => bashCall(row, "pi", command) !== ""
  );
  const id = bashCall(call, "pi", command);
  const result = await seenAfter(
    runner,
    view,
    call.line,
    `the result of the Bash call ${command}`,
    (row) =>
      bashResult(row, "pi", id) &&
      blocks(fields(row.message).content).some((part) => text(part.text).includes(marker))
  );
  return { call, result };
}

async function drawnOrder(
  view: ConversationPage,
  when: string,
  named: readonly Named[] | ((rows: readonly Row[]) => readonly Named[])
): Promise<{
  at: Record<string, number>;
  rows: Row[];
  failures: string[];
  rowFailures: string[];
}> {
  const rowFailures: string[] = [];
  const list = (rows: readonly Row[]) => (typeof named === "function" ? named(rows) : named);
  let rows: Row[] = [];
  let previous = "";
  let since = 0;
  await waitFor(
    `the rows ${when}`,
    async (budget) => {
      rows = await view.rows(budget, false, new Set());
      if (!list(rows).every(([, matches]) => rows.some(matches))) return undefined;
      const projection = rows.map(({ id }) => id).join("\n");
      const now = performance.now();
      if (projection !== previous) {
        previous = projection;
        since = now;
        return undefined;
      }
      return now - since >= 900 ? true : undefined;
    },
    60000,
    view.signal
  ).catch((error: unknown) => {
    if (!(error instanceof WaitTimeout)) throw error;
    rowFailures.push(`${when}: the rows did not settle for 900 ms`);
  });
  const order = namedOrder(when, rows, list(rows));
  rowFailures.push(...order.rowFailures);
  return { at: order.at, rows, failures: [...rowFailures, ...order.orderFailures], rowFailures };
}

export function namedOrder(
  when: string,
  rows: readonly Row[],
  named: readonly Named[]
): {
  at: Record<string, number>;
  rowFailures: string[];
  orderFailures: string[];
  failures: string[];
} {
  const rowFailures: string[] = [];
  const orderFailures: string[] = [];
  const at: Record<string, number> = {};
  let before: string | undefined;
  for (const [name, matches] of named) {
    at[name] = rows.findIndex(matches);
    const drawn = rows.filter(matches).length;
    if (drawn === 0) rowFailures.push(`${when}: ${name} is not drawn`);
    else if (drawn > 1) rowFailures.push(`${when}: ${name} is drawn ${drawn} times`);
    const above = before === undefined ? undefined : at[before];
    if (before !== undefined && above !== undefined && above >= 0 && drawn > 0) {
      if (above >= (at[name] ?? -1))
        orderFailures.push(`${when}: ${name} is drawn above ${before}`);
    }
    before = name;
  }
  return { at, rowFailures, orderFailures, failures: [...rowFailures, ...orderFailures] };
}

/** The FIFO case 2's held Bash call reads (`holdTurn`). */
const caseTwoGate = "local-order-case2";
const heldPrompt = `read -r _ < ./${caseTwoGate}`;

/**
 * What case 2 judges an observation of its rows by: the Send (`stored`), the peer's Envoy message
 * (`peer`, its marker) and the journal line it landed at between the press and the card
 * (`peerLine`, undefined where it landed anywhere else), the row the driver wrote after the card's
 * turn (`after`), the journal line `nativeLines` gives each drawn row's id (`lines`), and the line
 * of the card that took the Send (`card`).
 */
type CardCase = {
  stored: StoredSend;
  peer: string;
  peerLine: number | undefined;
  after: (row: Row) => boolean;
  lines: ReadonlyMap<string, number>;
  card: number;
};

/** The names case 2's order gives the rows that bound the Send where it names them on their own. */
const heldName = "the held turn's prompt";
const peerName = "the peer's Envoy message";
const afterName = "the row written after the card";

type CardBound = { id: string; line: number } | { by: string; id?: string; line?: number };
type CardBounds = { above: CardBound; below: CardBound; unkeyed: string[] };

export function cardBounds(rows: readonly Row[], c: CardCase): CardBounds {
  const held = holding(heldPrompt);
  const isPeer = holding(c.peer);
  const isSend = sendRow(c.stored);
  let last: { id: string; line: number } | undefined;
  let next: { id: string; line: number; driver: boolean } | undefined;
  for (const row of rows) {
    const line = c.lines.get(row.id);
    if (line === undefined) continue;
    if (line < c.card) {
      if (held(row) || isPeer(row) || (c.peerLine !== undefined && line <= c.peerLine)) continue;
      if (last === undefined || line > last.line) last = { id: row.id, line };
    } else if (line > c.card && (next === undefined || line < next.line)) {
      next = { id: row.id, line, driver: c.after(row) };
    }
  }
  const named = (by: string, matches: (row: Row) => boolean, line?: number): CardBound => {
    const id = rows.find(matches)?.id;
    return { by, id, line: line ?? (id === undefined ? undefined : c.lines.get(id)) };
  };
  const above =
    last ??
    (c.peerLine === undefined ? named(heldName, held) : named(peerName, isPeer, c.peerLine));
  const below =
    next === undefined || next.driver
      ? named(afterName, c.after)
      : { id: next.id, line: next.line };
  const top = rows.findIndex(held);
  const bottom = rows.findIndex(c.after);
  const unkeyed =
    top === -1 || bottom === -1
      ? []
      : rows
          .slice(top + 1, bottom)
          .filter((row) => !isSend(row) && !isPeer(row) && !c.lines.has(row.id))
          .map((row) => row.id);
  return { above, below, unkeyed };
}

export function cardBoundProblems(when: string, bounds: CardBounds): string[] {
  const { unkeyed } = bounds;
  if (unkeyed.length === 0) return [];
  const ids = unkeyed.length === 1 ? "an id" : "ids";
  return [
    `${when}: the thread draws ${unkeyed.join(", ")} between the held turn's prompt and the row written after the card under ${ids} no journal line names, so the Send's place at its card cannot be told`,
  ];
}

export function cardTakeOrder(c: CardCase): (rows: readonly Row[]) => Named[] {
  return (rows) => {
    const { above, below } = cardBounds(rows, c);
    const bound = (name: string, side: CardBound): Named[] =>
      "by" in side ? [] : [[name, (row: Row) => row.id === side.id]];
    return [
      [heldName, holding(heldPrompt)],
      ...(c.peerLine === undefined ? [] : [[peerName, holding(c.peer)] as const]),
      ...bound("the last row the session wrote before the card", above),
      ["the Send", sendRow(c.stored)],
      ...bound("the first row the session wrote after the card", below),
      [afterName, c.after],
    ];
  };
}

export function peerLanding(peer: number, pressed: number, card: number): string[] {
  const cannot = "so the reload cannot tell the card's place from the press time";
  if (peer <= pressed) {
    return [
      `the peer's Envoy message landed at journal line ${peer}, before the press after line ${pressed}, ${cannot}`,
    ];
  }
  if (peer >= card) {
    return [
      `the peer's Envoy message landed at journal line ${peer}, after the card at line ${card}, ${cannot}`,
    ];
  }
  return [];
}

export function cardTakeJournal(
  label: Runner["label"],
  rows: readonly TranscriptRow[],
  stored: StoredSend,
  peer: string,
  restart: number
): { card: TranscriptRow; peer: TranscriptRow } | undefined {
  const card = rows.find(
    (row) =>
      row.line > restart &&
      (label === "pi"
        ? custom("envoy-message")(row) && fields(row.details).dispatchMessageId === stored.id
        : roleOf(row) === "user" &&
          !exactUserText(row, stored.body) &&
          messageBody(row).join("\n").includes(stored.body))
  );
  const peerRow = rows.find((row) => roleOf(row) !== "assistant" && includes(row, peer));
  return card === undefined || peerRow === undefined ? undefined : { card, peer: peerRow };
}

async function rowAfterCard(
  runner: Runner,
  view: ConversationPage,
  marker: string
): Promise<{ line: number; written: string; drawn: (row: Row) => boolean }> {
  const after = (await runner.journal.read()).length;
  if (runner.label === "pi") {
    const written = `/conversation-history-cards 1 ${marker}`;
    const content = `${marker}-1`;
    await padWhenIdle(runner.runtime, written, view.signal);
    const card = await seenAfter(
      runner,
      view,
      after,
      "the card written after the card that took the Send",
      (row) => custom("envoy-message")(row) && text(row.content) === content
    );
    return { line: card.line, written, drawn: holding(content) };
  }
  const written = "/effort high";
  await padWhenIdle(runner.runtime, written, view.signal);
  const echo = await seenAfter(
    runner,
    view,
    after,
    "the /effort echo written after the card that took the Send",
    (row) => includes(row, "<command-name>/effort</command-name>")
  );
  const id = `u:${text(echo.uuid)}`;
  return { line: echo.line, written, drawn: (row) => row.id === id };
}

export function unansweredReplies(
  rows: readonly TranscriptRow[],
  held: readonly { line: number; reply: string }[]
): string[] {
  return held.flatMap(({ line, reply }) =>
    rows.some(
      (row) =>
        row.line > line &&
        roleOf(row) === "assistant" &&
        blocks(fields(row.message).content).some(
          (part) => part.type === "text" && text(part.text).includes(reply)
        )
    )
      ? []
      : [reply]
  );
}

async function answerOwed(runner: Runner, view: ConversationPage): Promise<void> {
  const owed = unansweredReplies(await rowsAfter(runner, 0), runner.owed);
  runner.owed.length = 0;
  if (owed.length === 0) return;
  const from = (await runner.journal.read()).length;
  await promptWhenIdle(
    runner.runtime,
    `Reply ${owed.join(" and ")} only. Do not call tools.`,
    view.signal
  );
  for (const reply of owed) await replyAfter(runner, view, from, reply);
}

type EarlierPresses = { presses: number; start: boolean; failure?: string };

async function pressEarlier(
  view: ConversationPage,
  named: readonly Named[]
): Promise<EarlierPresses> {
  const earlier: EarlierPresses = { presses: 0, start: false };
  try {
    while (earlier.presses < earlierPresses) {
      const rows = await within(
        "the thread's rows",
        (budget) => view.rows(budget, false, new Set()),
        15000,
        view.signal
      );
      if (named.every(([, matches]) => rows.some(matches))) break;
      const more = await view.loadEarlier();
      if (more === undefined) break;
      earlier.presses++;
      if (!more) {
        earlier.start = true;
        break;
      }
    }
  } catch (error) {
    view.signal.throwIfAborted();
    earlier.failure = failureStatus(error);
  }
  return earlier;
}

function caseReport(
  runner: Runner,
  kind: string,
  operation: string,
  failures: string[],
  evidence: Record<string, unknown>,
  verdict: NonNullable<Report["verdict"]>
): Report {
  return {
    baseline: verdict === "ordering defect witnessed" ? "wrong order" : "shown",
    evidence,
    failures,
    kind,
    operation,
    phase: `${runner.name} Send order`,
    ...(failures.length === 0 && { verdict }),
  };
}

async function laterAside(
  view: ConversationPage,
  rig: Rig,
  runner: Runner,
  baseline: boolean
): Promise<Report> {
  const { signal } = view;
  const kind = "case 1: a later Aside taken before an earlier Send that waits";
  const operation = `${runner.name} Send, then Aside, during a held turn`;
  const prefix = `${runner.prefix}-CASE1`;
  const sendReply = `${prefix}-SEND-ACK`;
  const asideReply = `${prefix}-ASIDE-ACK`;
  const asideCommand = `printf ${asideReply}`;
  const asideAsks =
    runner.label === "pi"
      ? `call the bash tool once with exact command \`${asideCommand}\``
      : `reply ${asideReply}`;
  const failures: string[] = [];
  const evidence: Record<string, unknown> = {};
  let verdict: NonNullable<Report["verdict"]> = baseline ? "ordering defect witnessed" : "shown";
  await waitIdle(runner.runtime, signal);
  const restore = await piWait(runner, true, signal);
  const closes: (() => Promise<void>)[] = [];
  let restoreModel = async () => {};
  try {
    if (runner.label === "pi") {
      const { id, provider } = fields(
        (await sendRpc(runner.runtime, { type: "get_state" }, "response", signal)).model
      );
      if (typeof id !== "string" || typeof provider !== "string") {
        throw new Error("Pi did not report its model");
      }
      restoreModel = async () => {
        await sendRpc(
          runner.runtime,
          { modelId: id, provider, type: "set_model" },
          "response",
          signal
        );
      };
      await sendRpc(
        runner.runtime,
        { modelId: "claude-sonnet-4-6", provider: "anthropic", type: "set_model" },
        "response",
        signal
      );
      evidence.model = "anthropic/claude-sonnet-4-6";
    }
    const first = await holdTurn(
      runner,
      view,
      "local-order-case1-first",
      `${prefix}-FIRST`,
      `${prefix}-FIRST-ACK`
    );
    closes.push(first.close);
    let second: { command: string; release: () => Promise<void> } | undefined;
    let steer = "";
    if (runner.label === "pi") {
      const name = "local-order-case1-second";
      const gate = await holdGate(join(runner.runtime.home, "cwd"), name);
      closes.push(async () => {
        await rm(gate.path, { force: true });
        await gate.handle.close().catch(() => {});
      });
      const command = `read -r _ < ./${name}; printf ${prefix}-SECOND`;
      second = { command, release: () => gate.handle.writeFile("release\n", { signal }) };
      steer = `Call the bash tool once with exact command \`${command}\`. In that same message, also give any reply an Aside asks of you.`;
      await sendRpc(runner.runtime, { message: steer, type: "steer" }, "response", signal);
      await piQueued(runner, view, "the steer in Pi's steering queue", (state) =>
        steeringQueue(state).includes(steer)
      );
    }
    const send = await press(
      view,
      runner,
      `Reply ${sendReply}. Do not call tools.`,
      "steer",
      baseline
    );
    if (runner.label === "pi") {
      evidence.queuedSend = steeringQueue(
        await piQueued(runner, view, "the Send behind the steer", (state) => {
          const queue = steeringQueue(state);
          return queue.length === 2 && queue[1] === send.stored.body;
        })
      );
    }
    const aside = await press(
      view,
      runner,
      `Aside: ${asideAsks} in your very next message, and go on with what was asked before.`,
      "aside",
      baseline
    );
    const accepted = await waitFor(
      "Dispatch's record that the session accepted the Aside",
      async () => {
        const attempt = await attemptTo(rig, aside.stored, runner.runtime.id);
        return typeof attempt.accepted_at === "string" ? attempt : undefined;
      },
      60000,
      signal
    );
    evidence.asideAccepted = accepted.accepted_at;
    if (runner.label === "pi") {
      const state = await sendRpc(runner.runtime, { type: "get_state" }, "response", signal);
      evidence.queuedAtRelease = state.queuedMessages;
    }
    failures.push(
      ...send.failures.map((failure) => `Send: ${failure}`),
      ...aside.failures.map((failure) => `Aside: ${failure}`)
    );
    evidence.bindings = { send: send.bound, aside: aside.bound };
    evidence.watches = { send: send.watch, aside: aside.watch };
    await first.release();
    const from = first.call.line;
    const asideRow = await seenAfter(runner, view, from, "the Aside's row", (row) =>
      takenRow(runner, row, aside.stored)
    );
    if (second !== undefined) {
      const { command, release } = second;
      await seenAfter(
        runner,
        view,
        from,
        "the second held call",
        (row) => bashCall(row, "pi", command) !== ""
      );
      await release();
    }
    const sendRowNative = await seenAfter(runner, view, from, "the Send's row", (row) =>
      takenRow(runner, row, send.stored)
    );
    const asideCall =
      runner.label === "pi"
        ? await bashAfter(runner, view, asideRow.line, asideCommand, asideReply)
        : undefined;
    const asideReplyRow =
      asideCall?.call ?? (await replyAfter(runner, view, asideRow.line, asideReply));
    const sendReplyRow = await replyAfter(runner, view, sendRowNative.line, sendReply);
    evidence.journal = {
      heldCall: first.call.line,
      aside: asideRow.line,
      asideReply: asideReplyRow.line,
      ...(asideCall && { asideReplyResult: asideCall.result.line }),
      send: sendRowNative.line,
      sendReply: sendReplyRow.line,
      steer,
    };
    const sendOrder = await bindingOrder(runner, send, sendRowNative.line);
    const asideOrder = await bindingOrder(runner, aside, asideRow.line);
    failures.push(
      ...sendOrder.map((failure) => `Send: ${failure}`),
      ...asideOrder.map((failure) => `Aside: ${failure}`)
    );
    if (asideRow.line > sendRowNative.line) {
      if (runner.label === "pi") {
        failures.push("Oh My Pi took the Aside after the earlier Send");
      } else {
        verdict = "runtime cannot produce";
        evidence.cannotProduce = {
          taken: "the Send before the Aside",
          bridgeWaits: await bridgeWaits(runner),
          sources: [
            "packages/daemon/internal/claudebridge/bridge.go (deliver, sendQueued)",
            "packages/claude-envoy/src/legion-inbox.ts (INBOX_CAPABILITIES)",
          ],
        };
      }
    }
    if (verdict !== "runtime cannot produce") {
      const named: Named[] = [
        ["the Aside", sendRow(aside.stored)],
        ["the Aside's reply", asideCall ? piRow(asideCall.call) : replyRow(asideReply)],
        ["the earlier Send", sendRow(send.stored)],
        ["the Send's reply", replyRow(sendReply)],
      ];
      const live = await drawnOrder(view, "live", named);
      await view.reload();
      const reloaded = await drawnOrder(view, "after a reload", named);
      evidence.order = { live: live.at, reload: reloaded.at };
      if (baseline) {
        failures.push(...live.rowFailures, ...reloaded.rowFailures);
        const sendAt = live.at["the earlier Send"] ?? -1;
        const asideAt = live.at["the Aside"] ?? -1;
        if (sendAt < 0 || asideAt < 0 || sendAt > asideAt) {
          failures.push("live: the baseline was expected to draw the earlier Send above the Aside");
        }
      } else {
        failures.push(...live.failures, ...reloaded.failures);
      }
    }
  } catch (error) {
    signal.throwIfAborted();
    failures.push(`native operation: ${failureStatus(error)}`);
  } finally {
    for (const close of closes) await close();
    await waitIdle(runner.runtime, signal).catch(() => {});
    await restoreModel().catch(() => {});
    await restore().catch(() => {});
  }
  return caseReport(runner, kind, operation, failures, evidence, verdict);
}

async function cardTake(view: ConversationPage, rig: Rig, runner: Runner): Promise<Report> {
  const { signal } = view;
  const kind = "case 2: a Send taken as a card after its relay closed";
  const operation = `${runner.name} Send held, then the session killed and resumed`;
  const prefix = `${runner.prefix}-CASE2`;
  const reply = `${prefix}-ACK`;
  const failures: string[] = [];
  const evidence: Record<string, unknown> = {};
  await waitIdle(runner.runtime, signal);
  const restore = await piWait(runner, false, signal);
  let restarted = false;
  let held: Held | undefined;
  try {
    held = await holdTurn(runner, view, caseTwoGate, `${prefix}-HELD`, `${prefix}-HELD-ACK`);
    const heldLine = held.call.line;
    const peer = `${prefix}-PEER`;
    // The bridge logs the peer's card under the inbox line's own id, so the card's line is the
    // first delivery it logs as waiting after the card is sent. Any other line logged by the press
    // would leave the gate below unable to tell which line it holds on, so that fails the case.
    const waitsBefore = runner.label === "cc" ? await bridgeWaits(runner) : 0;
    const peerEvent = text((await envoySend(rig, runner.runtime, peer, signal)).event_id);
    evidence.peerEvent = peerEvent;
    let peerLine = "";
    if (runner.label === "cc") {
      peerLine = await waitFor(
        "the bridge's line that the peer's message waits for the next step",
        async () => bridgeWaiting(await bridgeLog(runner))[waitsBefore],
        60000,
        signal
      );
      evidence.peerLine = peerLine;
      const waiting = bridgeWaiting(await bridgeLog(runner));
      if (waiting.length !== waitsBefore + 1) {
        throw new Error(
          `the bridge logged ${waiting.length - waitsBefore} waiting lines after the peer's card, not one: ${waiting.slice(waitsBefore).join(", ")}`
        );
      }
    }
    const pressed = (await runner.journal.read()).length;
    const send = await press(view, runner, `Reply ${reply}. Do not call tools.`, "steer", false);
    failures.push(...send.failures);
    evidence.binding = send.bound;
    evidence.watch = send.watch;
    if (runner.label === "pi") {
      evidence.queued = steeringQueue(
        await piQueued(runner, view, "the Send in Pi's steering queue", (state) =>
          steeringQueue(state).includes(send.stored.body)
        )
      );
      const handled = await seenAfter(
        runner,
        view,
        heldLine,
        "the Send's attempt recorded handled in the journal",
        (row) =>
          custom("envoy-dispatch-handled-attempt")(row) &&
          fields(row.data).message_id === send.stored.id
      );
      evidence.handledLine = handled.line;
    } else {
      evidence.accepted = await waitFor(
        "Dispatch's record that the session accepted the Send",
        async () =>
          paneHolds(
            await bridgeLog(runner),
            peerLine,
            await attemptTo(rig, send.stored, runner.runtime.id)
          ),
        60000,
        signal
      );
    }
    const early = await rowsAfter(runner, heldLine);
    if (early.some((row) => takenRow(runner, row, send.stored))) {
      throw new Error("The session took the Send before the relay closed");
    }
    const beforeRestart = (await runner.journal.read()).length;
    await restartSession(rig, runner.label, signal);
    restarted = true;
    await held.close();
    held = undefined;
    const taken = await waitFor(
      "the card that delivers the Send and the peer's Envoy message",
      async () =>
        cardTakeJournal(
          runner.label,
          await rowsAfter(runner, heldLine),
          send.stored,
          peer,
          beforeRestart
        ),
      180000,
      signal
    );
    const { card } = taken;
    await waitIdle(runner.runtime, signal);
    failures.push(...(await bindingOrder(runner, send, card.line)));
    const turns = (await rowsAfter(runner, 0)).filter((row) => takenRow(runner, row, send.stored));
    if (turns.length > 0) failures.push("the session also took the Send as its own turn");
    const after = await rowAfterCard(runner, view, `${prefix}-AFTER`);
    evidence.journal = {
      heldCall: heldLine,
      pressed,
      peer: taken.peer.line,
      card: card.line,
      after: after.line,
    };
    evidence.afterCard = after.written;
    const lines = await nativeLines(runner, await rowsAfter(runner, 0));
    const landing = peerLanding(taken.peer.line, pressed, card.line);
    failures.push(...landing);
    const c: CardCase = {
      stored: send.stored,
      peer,
      peerLine: landing.length === 0 ? taken.peer.line : undefined,
      after: after.drawn,
      lines,
      card: card.line,
    };
    const judge = async (when: string) => {
      const observed = await drawnOrder(view, when, cardTakeOrder(c));
      const bounds = cardBounds(observed.rows, c);
      failures.push(...observed.failures, ...cardBoundProblems(when, bounds));
      return { at: observed.at, bounds };
    };
    const live = await judge("live");
    if (c.peerLine !== undefined) {
      await view.reload();
      const reloaded = await judge("after a reload");
      evidence.order = { live: live.at, reload: reloaded.at };
      evidence.bounds = { live: live.bounds, reload: reloaded.bounds };
    } else {
      evidence.order = { live: live.at };
      evidence.bounds = { live: live.bounds };
    }
  } catch (error) {
    signal.throwIfAborted();
    failures.push(`native operation: ${failureStatus(error)}`);
  } finally {
    await held?.close();
    await waitIdle(runner.runtime, signal).catch(() => {});
    if (!restarted) await restore().catch(() => {});
  }
  return caseReport(runner, kind, operation, failures, evidence, "shown");
}

async function evict(
  runner: Runner,
  view: ConversationPage,
  marker: string
): Promise<(row: Row) => boolean> {
  const { signal } = view;
  const rows = AGENT_STREAM_LIMITS.historyMessages + 1;
  const count = runner.label === "pi" ? rows : Math.ceil(rows / 2);
  const after = (await runner.journal.read()).length;
  if (runner.label === "pi") {
    await promptWhenIdle(runner.runtime, `/conversation-history-cards ${count} ${marker}`, signal);
    await waitFor(
      "the padding cards",
      async () => {
        const cards = (await rowsAfter(runner, after)).filter(
          (row) => custom("envoy-message")(row) && text(row.content).startsWith(`${marker}-`)
        );
        return cards.length >= count ? true : undefined;
      },
      120000,
      signal
    );
    return (row) => [row.event.body, ...row.text].some((part) => part?.includes(marker));
  }
  for (let index = 1; index <= count; index++) {
    await promptWhenIdle(runner.runtime, `/effort ${index % 2 === 0 ? "medium" : "high"}`, signal);
  }
  const padding = await waitFor(
    "the padding commands' rows",
    async () => {
      const written = await rowsAfter(runner, after);
      const echoes = new Set(
        written
          .filter((row) => includes(row, "<command-name>/effort</command-name>"))
          .map((row) => text(row.uuid))
      );
      const outputs = written.filter(
        (row) =>
          row.type === "system" &&
          row.subtype === "local_command" &&
          echoes.has(text(row.parentUuid))
      );
      if (echoes.size < count || outputs.length < count) return undefined;
      return new Set([
        ...[...echoes].map((uuid) => `u:${uuid}`),
        ...outputs.map((row) => `e:${text(row.uuid)}`),
      ]);
    },
    120000,
    signal
  );
  return (row) => padding.has(row.id);
}

const RESUME_WINDOW_MS = 280000;

function takePlace(
  when: string,
  rows: readonly Row[],
  send: number,
  earlier: readonly Named[],
  later: readonly Named[],
  baseline: boolean
) {
  const drawn = [...earlier, ...later].map(([name, matches]) => {
    const at = rows.flatMap((row, index) => (matches(row) ? [index] : []));
    return [name, at] as const;
  });
  const earlierAt = drawn.slice(0, earlier.length);
  const laterAt = drawn.slice(earlier.length);
  const { aboveEarlier, belowLater } = takePlaceInversions(send, earlierAt, laterAt);
  const failures: string[] = [];
  if (!baseline) {
    for (const name of aboveEarlier) {
      failures.push(
        `${when}: the Send is drawn above ${name}, which the session wrote before its take`
      );
    }
    for (const name of belowLater) {
      failures.push(`${when}: ${name} is drawn above the Send, which the session took before it`);
    }
    if (send >= 0 && send === rows.length - 1) {
      failures.push(`${when}: the Send waits as the last row`);
    }
  }
  const place = {
    send,
    aboveEarlier,
    belowLater,
    earlier: Object.fromEntries(earlierAt),
    later: Object.fromEntries(laterAt.map(([name, at]) => [name, at.length] as const)),
    near: send < 0 ? [] : rows.slice(Math.max(0, send - 3), send + 4).map(({ id }) => id),
  };
  return { failures, place };
}

async function evictedTake(
  view: ConversationPage,
  runner: Runner,
  baseline: boolean
): Promise<Report> {
  const { signal } = view;
  const kind = "case 3: a taken Send whose turn the replay no longer holds, then a reload";
  const operation = `${runner.name} Send behind a held turn, then the replay filled`;
  const prefix = `${runner.prefix}-CASE3`;
  const reply = `${prefix}-ACK`;
  const heldReply = `${prefix}-HELD-ACK`;
  const failures: string[] = [];
  const evidence: Record<string, unknown> = {};
  await waitIdle(runner.runtime, signal);
  const restore = await piWait(runner, true, signal);
  const closes: (() => Promise<void>)[] = [];
  let held: HeldAnswer | undefined;
  try {
    const first = await holdTurn(
      runner,
      view,
      "local-order-case3-first",
      `${prefix}-FIRST`,
      heldReply
    );
    closes.push(first.close);
    let second: { command: string; release: () => Promise<void> } | undefined;
    let steer = "";
    if (runner.label === "pi") {
      const name = "local-order-case3-second";
      const gate = await holdGate(join(runner.runtime.home, "cwd"), name);
      closes.push(async () => {
        await rm(gate.path, { force: true });
        await gate.handle.close().catch(() => {});
      });
      const command = `read -r _ < ./${name}; printf ${prefix}-SECOND`;
      second = { command, release: () => gate.handle.writeFile("release\n", { signal }) };
      steer = `Call the bash tool once with exact command \`${command}\`. Do not reply before it returns.`;
      await sendRpc(runner.runtime, { message: steer, type: "steer" }, "response", signal);
      await piQueued(runner, view, "the steer in Pi's steering queue", (state) =>
        steeringQueue(state).includes(steer)
      );
    }
    const waitsBefore = await bridgeWaits(runner);
    const body = `Reply ${reply}. Do not call tools.`;
    held = await view.holdSendAnswer(body);
    const pressedAt = Date.now();
    const send = await press(view, runner, body, "steer", baseline, held);
    failures.push(...send.failures);
    evidence.binding = send.bound;
    evidence.watch = send.watch;
    if (runner.label === "pi") {
      evidence.queued = steeringQueue(
        await piQueued(runner, view, "the Send behind the steer", (state) => {
          const queue = steeringQueue(state);
          return queue.length === 2 && queue[1] === send.stored.body;
        })
      );
    } else {
      await waitFor(
        "the bridge's line that the Send waits for the next step",
        async () => ((await bridgeWaits(runner)) > waitsBefore ? true : undefined),
        60000,
        signal
      );
    }
    await first.release();
    const from = first.call.line;
    const journal: Record<string, number> = { heldCall: from };
    evidence.journal = journal;
    let earlier: Named[];
    if (second === undefined) {
      journal.heldReply = (await replyAfter(runner, view, from, heldReply)).line;
      earlier = [["the held turn's reply", replyRow(heldReply)]];
    } else {
      const { command, release } = second;
      const steerRow = await seenAfter(runner, view, from, "the steer's row", (row) =>
        exactUserText(row, steer)
      );
      const secondCall = await seenAfter(
        runner,
        view,
        from,
        "the second held call",
        (row) => bashCall(row, "pi", command) !== ""
      );
      await release();
      journal.steer = steerRow.line;
      journal.secondCall = secondCall.line;
      evidence.rowIds = {
        heldCall: piRowIds(first.call),
        steer: piRowIds(steerRow),
        secondCall: piRowIds(secondCall),
      };
      earlier = [
        ["the held call", piRow(first.call)],
        ["the steer", piRow(steerRow)],
        ["the second held call", piRow(secondCall)],
      ];
    }
    const taken = await seenAfter(runner, view, from, "the session's take of the Send", (row) =>
      takenRow(runner, row, send.stored)
    );
    const written = [journal.heldReply, journal.steer, journal.secondCall];
    if (written.some((line) => line !== undefined && line > taken.line)) {
      throw new Error("The session took the Send before the held turn's rows");
    }
    const replied = await replyAfter(runner, view, taken.line, reply);
    await waitIdle(runner.runtime, signal);
    failures.push(...(await bindingOrder(runner, send, taken.line)));
    journal.take = taken.line;
    journal.reply = replied.line;
    const answer: Named = ["its reply", runner.label === "pi" ? piRow(replied) : replyRow(reply)];
    const named: Named[] = [...earlier, ["the Send", sendRow(send.stored)], answer];
    const live = await drawnOrder(view, "live", named);
    failures.push(...(baseline ? live.rowFailures : live.failures));
    evidence.keptTakes = (await view.keptTakes(runner.runtime.id)).includes(send.stored.id);
    const padding = await evict(runner, view, `${prefix}-PAD`);
    const elapsed = Date.now() - pressedAt;
    journal.pressedToReloadMs = elapsed;
    if (elapsed > RESUME_WINDOW_MS) {
      throw new Error(`The reload came ${elapsed} ms after the press, past the resume window`);
    }
    await held.stop();
    await view.reload();
    await held.drop();
    held = undefined;
    const later: Named[] = [answer, ["a padding row", padding]];
    const reloaded = await drawnOrder(view, "after a reload", [["the Send", sendRow(send.stored)]]);
    failures.push(...reloaded.failures);
    if (!reloaded.rows.some(padding)) failures.push("after a reload: no padding row is drawn");
    const opening = takePlace(
      "after a reload",
      reloaded.rows,
      reloaded.at["the Send"] ?? -1,
      earlier,
      later,
      baseline
    );
    failures.push(...opening.failures);
    const when = "after a reload and Load earlier turns";
    const presses = await pressEarlier(view, named);
    if (presses.failure !== undefined) failures.push(`${when}: ${presses.failure}`);
    const paged = await drawnOrder(view, when, named);
    failures.push(...paged.rowFailures);
    if (!paged.rows.some(padding)) failures.push(`${when}: no padding row is drawn`);
    const sendAt = paged.at["the Send"] ?? -1;
    const pages = takePlace(when, paged.rows, sendAt, earlier, later, baseline);
    failures.push(...pages.failures);
    if (!baseline && paged.rows[sendAt]?.testId === "agent-send-held") {
      failures.push(`${when}: the Send shows its held controls`);
    }
    evidence.order = { live: live.at, reload: opening.place, pages: { ...pages.place, presses } };
    if (baseline && ![opening, pages].some(({ place }) => place.aboveEarlier.length > 0)) {
      failures.push(
        "after a reload: the baseline was expected to draw the Send above a row the session wrote before its take"
      );
    }
  } catch (error) {
    signal.throwIfAborted();
    failures.push(`native operation: ${failureStatus(error)}`);
  } finally {
    for (const close of closes) await close();
    await held?.stop().catch(() => {});
    await held?.drop().catch(() => {});
    await waitIdle(runner.runtime, signal).catch(() => {});
    await restore().catch(() => {});
  }
  return caseReport(
    runner,
    kind,
    operation,
    failures,
    evidence,
    baseline ? "ordering defect witnessed" : "shown"
  );
}

async function neverTaken(view: ConversationPage, rig: Rig, runner: Runner): Promise<Report> {
  const { signal } = view;
  const kind = "case 4: a Send the session never takes";
  const operation = `${runner.name} Send withdrawn by the live view's Stop`;
  const prefix = `${runner.prefix}-CASE4`;
  const reply = `${prefix}-ACK`;
  const after = `${prefix}-AFTER-ACK`;
  const failures: string[] = [];
  const evidence: Record<string, unknown> = {};
  await waitIdle(runner.runtime, signal);
  const restore = await piWait(runner, false, signal);
  let held: Held | undefined;
  try {
    held = await holdTurn(
      runner,
      view,
      "local-order-case4",
      `${prefix}-HELD`,
      `${prefix}-HELD-ACK`
    );
    const waitsBefore = await bridgeWaits(runner);
    const send = await press(view, runner, `Reply ${reply}. Do not call tools.`, "steer", false);
    failures.push(...send.failures);
    evidence.binding = send.bound;
    evidence.watch = send.watch;
    if (runner.label === "pi") {
      await piQueued(runner, view, "the Send in Pi's steering queue", (state) =>
        steeringQueue(state).includes(send.stored.body)
      );
    } else {
      await waitFor(
        "the bridge's line that the Send waits for the next step",
        async () => ((await bridgeWaits(runner)) > waitsBefore ? true : undefined),
        60000,
        signal
      );
    }
    await view.stop();
    const withdrawn = await waitFor(
      "Dispatch's record that the Stop withdrew the Send",
      async () => {
        const attempt = await attemptTo(rig, send.stored, runner.runtime.id);
        return typeof attempt.withdrawn_at === "string" ? attempt : undefined;
      },
      60000,
      signal
    );
    const heldLine = held.call.line;
    await held.close();
    held = undefined;
    await waitIdle(runner.runtime, signal);
    const afterLine = (await runner.journal.read()).length;
    await promptWhenIdle(runner.runtime, `Reply ${after}. Do not call tools.`, signal);
    const replied = await replyAfter(runner, view, afterLine, after);
    await waitIdle(runner.runtime, signal);
    failures.push(...(await bindingOrder(runner, send, undefined)));
    const turns = (await rowsAfter(runner, heldLine)).filter((row) =>
      enteredConversation(runner, row, send.stored)
    );
    if (turns.length > 0) failures.push("the session took the withdrawn Send");
    evidence.delivery = {
      accepted_at: withdrawn.accepted_at ?? null,
      withdrawn_at: withdrawn.withdrawn_at,
      state: withdrawn.state,
    };
    evidence.journal = {
      heldCall: heldLine,
      rowsOfTheSend: turns.length,
      laterReply: replied.line,
    };
    const live = await drawnOrder(view, "live", [
      ["the later reply", replyRow(after)],
      ["the Send", sendRow(send.stored)],
    ]);
    if (live.rows.length > 0 && live.at["the Send"] !== live.rows.length - 1) {
      failures.push("live: the never-taken Send is not the last row");
    }
    failures.push(...live.failures);
    await view.reload();
    const reloaded = await drawnOrder(view, "after a reload", [
      ["the held turn's prompt", holding(`read -r _ < ./local-order-case4`)],
      ["the Send", sendRow(send.stored)],
      ["the later prompt", holding(`Reply ${after}.`)],
      ["the later reply", replyRow(after)],
    ]);
    evidence.order = { live: live.at, reload: reloaded.at };
    failures.push(...reloaded.failures);
  } catch (error) {
    signal.throwIfAborted();
    failures.push(`native operation: ${failureStatus(error)}`);
  } finally {
    await held?.close();
    await waitIdle(runner.runtime, signal).catch(() => {});
    await restore().catch(() => {});
  }
  return caseReport(runner, kind, operation, failures, evidence, "shown");
}

export async function sendOrderScenario(
  view: ConversationPage,
  rig: Rig,
  control: 1 | 3 | undefined
): Promise<Report[]> {
  const baseline = control !== undefined;
  const reports: Report[] = [];
  for (const label of ["pi", "cc"] as const) {
    const runtime = rig[label];
    const runner: Runner = {
      label,
      name: label === "pi" ? "Oh My Pi" : "Claude Code",
      runtime,
      journal: new Journal(runtime.transcript),
      prefix: `CONVERSATION-${label.toUpperCase()}-ORDER`,
      owed: [],
    };
    const aside = (view: ConversationPage) => laterAside(view, rig, runner, baseline);
    const evicted = (view: ConversationPage) => evictedTake(view, runner, baseline);
    const cases: ((view: ConversationPage) => Promise<Report>)[] =
      control === 1
        ? [aside]
        : control === 3
          ? [evicted]
          : [
              aside,
              evicted,
              (view: ConversationPage) => neverTaken(view, rig, runner),
              (view: ConversationPage) => cardTake(view, rig, runner),
            ];
    for (const run of cases) {
      view.signal.throwIfAborted();
      await waitIdle(runtime, view.signal);
      await answerOwed(runner, view);
      await view.open(runtime.id);
      reports.push(await run(view));
    }
  }
  return reports;
}
