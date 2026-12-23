import { randomUUID } from "node:crypto";
import { appendFile, readdir, readFile, stat } from "node:fs/promises";
import { join, resolve } from "node:path";
import { AGENT_STREAM_LIMITS, comparableLines } from "@legion/contracts";
import type { ConversationPage, Row, StoredSend, Wire } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  dispatchLogRefusals,
  type HistoryProbeRecord,
  historyProbesOwed,
  type Report,
  unreportedFailures,
} from "./live-conversation-check";
import { contextRecord, inboxRecord } from "./live-conversation-codex-inbox";
import {
  blocks,
  type CodexRuntime,
  digest,
  type Fields,
  fields,
  Journal,
  type Rig,
  readObject,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
  within,
} from "./live-conversation-runtime";
import {
  earlierPresses,
  envoySource,
  post,
  recordFailure,
  user,
} from "./live-conversation-scenarios";
import { historyProbeExcused } from "./live-conversation-verdict";
import { liveSocketURL, SCRIPT_WEB_BUILD } from "./live-socket";

const repository = resolve(import.meta.dir, "../../..");
export const codexFixture = join(
  repository,
  "packages/claude-envoy/tests/fixtures/codex/rollout-kinds.jsonl"
);
export const codexFixtureFrames = join(
  repository,
  "packages/claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json"
);
const fixtureDeliveries: Record<string, true> = {
  "idle-envoy": true,
  "idle-dispatch": true,
  "inbox-wrapper": true,
  "session-start": true,
};

export function codexOf(rig: Rig): CodexRuntime {
  if (rig.codex === undefined) throw new Error("The stack started no Codex session (--codex)");
  return rig.codex;
}

export async function codexMergeBase(
  checkout: string,
  env: Record<string, string | undefined> = process.env,
  remedy?: string
): Promise<string> {
  const git = async (...args: string[]) => {
    const child = Bun.spawn(["git", "-C", checkout, ...args], {
      env,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { status, out: out.trim(), err: err.trim() };
  };
  const derived = "the merge base is derived from origin's main, and";
  const fetched = await git(
    "fetch",
    "--quiet",
    "--no-tags",
    "origin",
    "+refs/heads/main:refs/remotes/origin/main"
  );
  const then = remedy === undefined ? "" : `; ${remedy}`;
  if (fetched.status !== 0) {
    throw new Error(`${derived} git fetch of main in ${checkout} failed: ${fetched.err}${then}`);
  }
  const base = await git("merge-base", "origin/main", "HEAD");
  if (base.status !== 0 || base.out === "") {
    throw new Error(
      `${derived} git merge-base origin/main HEAD in ${checkout} failed: ${base.err}${then}`
    );
  }
  return base.out;
}

export function driverMergeBase(
  run: { oldPlugin: boolean; baseline: boolean; codexHistory: boolean; pluginsFrom?: string },
  checkout: string,
  env: Record<string, string | undefined> = process.env
): Promise<string | undefined> {
  if (run.oldPlugin) return codexMergeBase(checkout, env);
  if (run.pluginsFrom !== undefined || !run.baseline || !run.codexHistory) {
    return Promise.resolve(undefined);
  }
  return codexMergeBase(
    checkout,
    env,
    "--plugins-from names the plugins' revision instead and skips the fetch"
  );
}

export async function codexFixtureLines(): Promise<{ lines: string[]; sha256: string }> {
  const raw = await readFile(codexFixture, "utf8");
  return { lines: raw.split("\n").filter((line) => line !== ""), sha256: digest(raw) };
}

async function appendRollout(codex: CodexRuntime, lines: readonly string[]): Promise<void> {
  if (lines.length > 0) await appendFile(codex.transcript, `${lines.join("\n")}\n`);
}

function rolloutLine(type: string, payload: Fields): string {
  return JSON.stringify({ timestamp: new Date().toISOString(), type, payload });
}

function payloadIdOf(row: Fields): string {
  const payload = fields(row.payload);
  return text(payload.id) || text(fields(payload.item).id);
}

export function userMessageOf(row: Fields): Fields | undefined {
  const payload = fields(row.payload);
  const item = fields(payload.item);
  return row.type === "event_msg" &&
    payload.type === "item_completed" &&
    item.type === "UserMessage"
    ? item
    : undefined;
}

function itemWords(item: Fields): string {
  return blocks(item.content)
    .flatMap((part) => (typeof part.text === "string" ? [part.text] : []))
    .join("\n");
}

/** Each user message of the rollout `raw` with the line Codex wrote it on, numbered from 1 as the
 *  journal numbers them, the byte that line starts at, and its words. */
function userRows(raw: string): { line: number; start: number; words: string }[] {
  const rows: { line: number; start: number; words: string }[] = [];
  let start = 0;
  for (const [index, line] of raw.split("\n").entries()) {
    const item = userMessageOf(readObject(line));
    if (item !== undefined) rows.push({ line: index + 1, start, words: itemWords(item) });
    start += Buffer.byteLength(line) + 1;
  }
  return rows;
}

/**
 * The record of the plugin of an earlier release (`turns/<thread>.queued/`, which kept for each
 * line it handed `codex queue` with a take its argument, the rollout's size before the run, its
 * place and the take) that names the user message on line `line`, by that release's own rule (its
 * `codexTakes.observe`): each user row, in the rollout's order, takes the first record, by place,
 * that no row took yet, kept no later than the row's first byte, whose argument has the row's
 * comparable lines. Never the words alone: a row of the same words written before a record was
 * kept takes none of it.
 */
export function earlierQueuedRecord(
  rows: readonly { line: number; start: number; words: string }[],
  records: readonly Fields[],
  line: number
): Fields | undefined {
  const pending = [...records].sort((a, b) => Number(a.order) - Number(b.order));
  const key = (words: string): string => comparableLines(words).join("\n");
  for (const row of rows) {
    const index = pending.findIndex(
      (record) =>
        Number(record.afterByte) <= row.start && key(text(record.argument)) === key(row.words)
    );
    const [taken] = index < 0 ? [] : pending.splice(index, 1);
    if (row.line === line) return taken;
  }
  return undefined;
}

function inboxOf(codex: CodexRuntime): string {
  return join(codex.pluginData, "codex-inbox", encodeURIComponent(codex.id));
}

async function waitingWords(codex: CodexRuntime): Promise<string[]> {
  const directory = join(inboxOf(codex), "waiting");
  let names: string[];
  try {
    names = (await readdir(directory)).filter((name) => name.endsWith(".json")).sort();
  } catch {
    return [];
  }
  const words: string[] = [];
  for (const name of names) {
    try {
      words.push(text(readObject(await readFile(join(directory, name), "utf8")).content));
    } catch {}
  }
  return words;
}

async function queuedRecord(
  codex: CodexRuntime,
  line: number,
  clientId: string
): Promise<Fields[]> {
  const own = await inboxRecord(join(inboxOf(codex), "sent", `${clientId}.json`));
  if (own.length > 0) return own;
  const directory = join(codex.pluginData, "turns", `${encodeURIComponent(codex.id)}.queued`);
  let names: string[];
  try {
    names = (await readdir(directory)).filter((name) => name.endsWith(".json"));
  } catch {
    return [];
  }
  const records = await Promise.all(
    names.map(async (name) => readObject(await readFile(join(directory, name), "utf8")))
  );
  const named = earlierQueuedRecord(
    userRows(await readFile(codex.transcript, "utf8")),
    records,
    line
  );
  if (named === undefined) return [];
  const { argument: _argument, ...rest } = named;
  return [rest];
}

export type CodexDelivery = {
  path: "queue" | "hook";
  sender: "envoy" | "person";
  words: string;
  got?: string;
  eventId?: string;
  dispatchMessageId?: string;
  line: number;
  itemId?: string;
  clientId?: string;
  record: Fields[];
};

export type CodexStep = {
  rig: Rig;
  codex: CodexRuntime;
  journal: Journal;
  signal: AbortSignal;
};

async function sendEnvoy(step: CodexStep, message: string): Promise<string> {
  const { event_id } = await post(
    step.rig.listener,
    "/v1/messages/send",
    {
      message,
      source: "agent",
      source_session: "conversation-driver",
      target_session: step.codex.id,
    },
    step.signal
  );
  return text(event_id);
}

export async function sendPerson(step: CodexStep, body: string): Promise<StoredSend> {
  const stored = await post(
    step.rig.url,
    `/api/v1/agents/${encodeURIComponent(step.codex.id)}/messages`,
    { body, delivery: "steer" },
    step.signal,
    { "X-Dispatch-User": step.rig.person }
  );
  if (typeof stored.id !== "string" || stored.body !== body) {
    throw new Error("Dispatch did not store the person's exact message to the Codex session");
  }
  return { body, id: stored.id };
}

async function queuedRow(
  step: CodexStep,
  after: number,
  words: string,
  what: string
): Promise<Omit<CodexDelivery, "sender" | "words" | "eventId" | "dispatchMessageId">> {
  const row = await waitFor(
    what,
    async () =>
      (await step.journal.read()).find((row) => {
        const item = userMessageOf(row);
        return row.line > after && item !== undefined && itemWords(item).includes(words);
      }),
    90000,
    step.signal
  );
  await waitFor(
    `the end of the turn ${what} started`,
    async () =>
      (await step.journal.read()).find(
        (later) =>
          later.line > row.line &&
          later.type === "event_msg" &&
          fields(later.payload).type === "task_complete"
      ),
    30000,
    step.signal
  );
  const item = userMessageOf(row) ?? {};
  const got = itemWords(item);
  const clientId = text(item.client_id);
  return {
    path: "queue",
    got,
    line: row.line,
    itemId: text(item.id),
    clientId,
    record: await queuedRecord(step.codex, row.line, clientId),
  };
}

export async function queuedCard(step: CodexStep, message: string): Promise<CodexDelivery> {
  const after = (await step.journal.read()).length;
  const eventId = await sendEnvoy(step, message);
  const queued = await queuedRow(step, after, message, "the queued Envoy card");
  return { ...queued, sender: "envoy", words: message, eventId };
}

export async function queuedPerson(
  step: CodexStep,
  send: () => Promise<StoredSend>
): Promise<{ delivery: CodexDelivery; stored: StoredSend }> {
  const after = (await step.journal.read()).length;
  const stored = await send();
  const queued = await queuedRow(step, after, stored.body, "the person's queued message");
  const { body, id } = stored;
  return { delivery: { ...queued, sender: "person", words: body, dispatchMessageId: id }, stored };
}

async function postToolUse(step: CodexStep, input: Fields): Promise<string[]> {
  const { codex } = step;
  const declared = readObject(await readFile(join(codex.plugin, "hooks/hooks.json"), "utf8"));
  const contexts: string[] = [];
  for (const group of blocks(fields(declared.hooks).PostToolUse)) {
    for (const hook of blocks(group.hooks)) {
      if (hook.type !== "command" || typeof hook.command !== "string") continue;
      const ran = Bun.spawn(["sh", "-c", hook.command], {
        cwd: codex.cwd,
        env: {
          PATH: process.env.PATH ?? "",
          HOME: join(codex.home, "home"),
          TMPDIR: join(codex.home, "tmp"),
          CODEX_HOME: codex.codexHome,
          PLUGIN_ROOT: codex.plugin,
          PLUGIN_DATA: codex.pluginData,
        },
        stdin: new Blob([JSON.stringify({ ...input, hook_event_name: "PostToolUse" })]),
        stdout: "pipe",
        stderr: "pipe",
      });
      const timeout = typeof hook.timeout === "number" ? hook.timeout : 60;
      const timer = setTimeout(() => ran.kill("SIGKILL"), timeout * 1000);
      const [printed] = await Promise.all([
        new Response(ran.stdout).text(),
        new Response(ran.stderr).text(),
        ran.exited,
      ]);
      clearTimeout(timer);
      const context = fields(readObject(printed).hookSpecificOutput).additionalContext;
      if (typeof context === "string" && context !== "") contexts.push(context);
    }
  }
  return contexts;
}

async function endTurn(step: CodexStep, turnId: string): Promise<void> {
  await appendRollout(step.codex, [
    rolloutLine("event_msg", { type: "task_complete", turn_id: turnId, last_agent_message: null }),
  ]);
}

async function inTurn<T>(
  step: CodexStep,
  probe: string,
  during: (turnId: string) => Promise<T>
): Promise<{ result: T; card: CodexDelivery; queued: CodexDelivery[] }> {
  const queued: CodexDelivery[] = [];
  for (let attempt = 1; attempt <= 5; attempt++) {
    const turnId = randomUUID();
    await appendRollout(step.codex, [
      rolloutLine("turn_context", { turn_id: turnId, cwd: step.codex.cwd, model: "standin-model" }),
      rolloutLine("event_msg", {
        type: "task_started",
        turn_id: turnId,
        started_at: Math.floor(Date.now() / 1000),
      }),
    ]);
    try {
      const after = (await step.journal.read()).length;
      const message = `${probe}: an Envoy card for the running turn (try ${attempt}).`;
      const eventId = await sendEnvoy(step, message);
      const landed = await waitFor(
        "the Envoy card in the session's inbox or in its queue",
        async () => {
          if ((await waitingWords(step.codex)).some((words) => words.includes(message))) {
            return "inbox";
          }
          const rows = await step.journal.read();
          return rows.some((row) => {
            const item = userMessageOf(row);
            return row.line > after && item !== undefined && itemWords(item).includes(message);
          })
            ? "queue"
            : undefined;
        },
        60000,
        step.signal
      );
      if (landed === "inbox") {
        const card: CodexDelivery = {
          path: "hook",
          sender: "envoy",
          words: message,
          eventId,
          line: 0,
          record: [],
        };
        return { result: await during(turnId), card, queued };
      }
      queued.push({
        ...(await queuedRow(step, after, message, "the card queued before the turn")),
        sender: "envoy",
        words: message,
        eventId,
      });
    } finally {
      await endTurn(step, turnId);
    }
  }
  throw new Error("The plugin's follower never read a turn's start before its card arrived");
}

/** A hook's context as Codex writes it into the rollout: a message of its own holding one
 *  developer item of kind `hooks.additional_context`, word for word, under the running turn
 *  `turnId` where one runs. */
function hookContextLine(payloadId: string, context: string, turnId?: string): string {
  return rolloutLine("response_item", {
    type: "message",
    id: payloadId,
    role: "developer",
    content: [{ type: "input_text", text: context }],
    internal_chat_message_metadata_passthrough: {
      ...(turnId !== undefined && { turn_id: turnId }),
      content_item_kinds: ["hooks.additional_context"],
    },
  });
}

async function hookCall(
  step: CodexStep,
  turnId: string
): Promise<{ payloadId: string; context: string }> {
  const callId = `call-conversation-${randomUUID()}`;
  await appendRollout(step.codex, [
    rolloutLine("response_item", {
      type: "function_call",
      id: `fc-conversation-${randomUUID()}`,
      name: "exec_command",
      arguments: JSON.stringify({ cmd: "true" }),
      call_id: callId,
    }),
  ]);
  const contexts = await postToolUse(step, {
    session_id: step.codex.id,
    turn_id: turnId,
    transcript_path: step.codex.transcript,
    cwd: step.codex.cwd,
    model: "standin-model",
    tool_name: "exec_command",
    tool_input: { cmd: "true" },
    tool_response: "",
  });
  const [context] = contexts;
  if (contexts.length !== 1 || context === undefined) {
    throw new Error(
      `The plugin's PostToolUse hooks gave Codex ${contexts.length} contexts, not one`
    );
  }
  const payloadId = `msg-conversation-hook-${randomUUID()}`;
  await appendRollout(step.codex, [
    hookContextLine(payloadId, context, turnId),
    rolloutLine("response_item", { type: "function_call_output", call_id: callId, output: "" }),
  ]);
  return { payloadId, context };
}

async function hookContext(
  step: CodexStep,
  taken: { payloadId: string; context: string },
  what: string
): Promise<{ line: number; record: Fields[] }> {
  const row = await waitFor(
    `the hook's context of ${what} in the rollout`,
    async () => (await step.journal.read()).find((row) => payloadIdOf(row) === taken.payloadId),
    30000,
    step.signal
  );
  const record = await contextRecord(inboxOf(step.codex), step.journal, row.line, taken.context);
  return { line: row.line, record };
}

/** `printed` as a JSON object, or undefined where it is none. */
function jsonObject(printed: string): Fields | undefined {
  try {
    const value: unknown = JSON.parse(printed);
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? fields(value)
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Each context the plugin's `SessionStart` hooks gave Codex when the stand-in started the session,
 * with its hook's command, in the order they ran. The stand-in runs them as Codex runs them and
 * writes what each printed, and its exit status, only to its hook log (`hookLog`,
 * `CodexRuntime.hookLog`). A hook that exited 0 gives the `additionalContext` of its JSON output,
 * or else its whole output trimmed, which Codex takes as the context, as
 * `codex-hook.js session-start` prints it.
 */
export async function sessionStartContexts(
  hookLog: string
): Promise<{ command: string; context: string }[]> {
  const log = await readFile(hookLog, "utf8");
  return log.split("\n").flatMap((line) => {
    const ran = readObject(line);
    if (ran.event !== "SessionStart" || ran.code !== 0) return [];
    const printed = text(ran.stdout).trim();
    const output = jsonObject(printed);
    const context =
      output === undefined ? printed : text(fields(output.hookSpecificOutput).additionalContext);
    return context === "" ? [] : [{ command: text(ran.command), context }];
  });
}

/**
 * Writes each context the session's own `SessionStart` hooks gave Codex (`sessionStartContexts`)
 * into the rollout as Codex writes a hook's context (`hookContextLine`), in the order the hooks
 * ran, under entry ids that name `tag`. Answers each with its entry id, its hook's command, its
 * text and what the plugin kept of that one context (`contextRecord`).
 */
async function sessionStart(
  codex: CodexRuntime,
  journal: Journal,
  tag: string
): Promise<{ payloadId: string; command: string; context: string; record: Fields[] }[]> {
  const contexts = await sessionStartContexts(codex.hookLog);
  if (contexts.length === 0) {
    throw new Error("The session's SessionStart hooks gave Codex no context");
  }
  const written = contexts.map((started, index) => ({
    ...started,
    payloadId: `msg-conversation-session-start-${tag}-${index + 1}`,
  }));
  await appendRollout(
    codex,
    written.map(({ payloadId, context }) => hookContextLine(payloadId, context))
  );
  const rows = await journal.read();
  return Promise.all(
    written.map(async (started) => {
      const row = rows.find((row) => payloadIdOf(row) === started.payloadId);
      if (row === undefined) throw new Error(`The rollout holds no row of ${started.payloadId}`);
      return {
        ...started,
        record: await contextRecord(inboxOf(codex), journal, row.line, started.context),
      };
    })
  );
}

type HookDelivery = CodexDelivery & { contextId: string };

export async function hookTurn(
  step: CodexStep,
  probe: string,
  send: () => Promise<StoredSend>
): Promise<{
  card: HookDelivery;
  person: HookDelivery;
  stored: StoredSend;
  queued: CodexDelivery[];
}> {
  const {
    result: taken,
    card,
    queued,
  } = await inTurn(step, probe, async (turnId) => {
    const stored = await send();
    const cardCall = await hookCall(step, turnId);
    await waitFor(
      "the person's message in the session's inbox",
      async () => ((await waitingWords(step.codex)).includes(stored.body) ? true : undefined),
      60000,
      step.signal
    );
    return { stored, cardCall, personCall: await hookCall(step, turnId) };
  });
  const cardContext = await hookContext(step, taken.cardCall, "the Envoy card");
  const personContext = await hookContext(step, taken.personCall, "the person's message");
  return {
    card: { ...card, ...cardContext, contextId: taken.cardCall.payloadId },
    person: {
      path: "hook",
      sender: "person",
      words: taken.stored.body,
      dispatchMessageId: taken.stored.id,
      ...personContext,
      contextId: taken.personCall.payloadId,
    },
    stored: taken.stored,
    queued,
  };
}

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

export function personLiveSocket(dispatch: string): URL {
  return liveSocketURL(dispatch, SCRIPT_WEB_BUILD);
}

async function publishedFrame(
  step: CodexStep,
  what: string,
  wanted: (message: Fields) => boolean,
  ms: number
): Promise<Fields> {
  const url = personLiveSocket(step.rig.url);
  const headers = { "X-Dispatch-User": step.rig.person };
  const sub = "published-frame";
  return within(
    what,
    async ({ signal }) => {
      const found = Promise.withResolvers<Fields>();
      const stop = () => found.reject(signal.reason);
      signal.addEventListener("abort", stop, { once: true });
      const socket = new BunWebSocket(url.href, { headers });
      socket.addEventListener("open", () => {
        const view = { kind: "agent", session_id: step.codex.id };
        socket.send(JSON.stringify({ sub, type: "subscribe", view }));
      });
      socket.addEventListener("message", (event) => {
        const relayed = readObject(String(event.data));
        if (relayed.type === "error" && (relayed.sub === undefined || relayed.sub === sub)) {
          const { code, message } = relayed;
          found.reject(
            new Error(`Dispatch refused the agent view: ${text(code)}: ${text(message)}`)
          );
          return;
        }
        if (relayed.sub !== sub) return;
        if (relayed.type === "ended") {
          found.reject(new Error(`Dispatch ended the agent view (${text(relayed.reason)})`));
          return;
        }
        if (relayed.type !== "agent" || relayed.event === "responder") return;
        const data = fields(relayed.data);
        for (const frame of relayed.event === "replay" ? blocks(data.frames) : [data]) {
          if (frame.kind === "message" && wanted(fields(frame.message))) found.resolve(frame);
        }
      });
      socket.addEventListener("close", (event) => {
        found.reject(new Error(`the live socket closed (${event.code} ${event.reason})`));
      });
      try {
        return await found.promise;
      } finally {
        signal.removeEventListener("abort", stop);
        socket.close(1000);
      }
    },
    ms,
    step.signal
  );
}

export function cardCase(
  kind: string,
  operation: string,
  id: string,
  delivery: CodexDelivery
): Check {
  return {
    baseline: "missing",
    eventBody: () => [delivery.words],
    id,
    kind,
    operation,
    select: (rows) => rows.find((row) => row.line === delivery.line),
    source: envoySource,
    testId: user,
  };
}

export function personCase(
  kind: string,
  operation: string,
  stored: StoredSend,
  line: number
): Check {
  return {
    baseline: "missing",
    dispatch: stored,
    kind,
    operation,
    role: "user",
    select: (rows) => rows.find((row) => row.line === line),
    testId: user,
  };
}

function fixtureRow(rows: readonly TranscriptRow[], id: string): TranscriptRow | undefined {
  const core = id.startsWith("e:") ? id.slice(2) : id;
  if (core.startsWith("codex-line-")) {
    const ordinal = Number(core.slice("codex-line-".length));
    return rows.find((row) => row.ordinal === ordinal);
  }
  const colon = core.lastIndexOf(":");
  const index = core.slice(colon + 1);
  const indexed = colon > 0 && index !== "" && Number.isInteger(Number(index));
  const entry = indexed ? core.slice(0, colon) : core;
  return (
    rows.find((row) => payloadIdOf(row) === entry) ??
    rows.find((row) => core.startsWith(`codex-${text(row.timestamp)}-`))
  );
}

async function fixtureEvents(): Promise<
  { entry: string; id: string; source: string; body: string[] }[]
> {
  const frames = blocks(JSON.parse(await readFile(codexFixtureFrames, "utf8")));
  return frames.flatMap((frame) => {
    const message = fields(frame.message);
    const id = text(message.id);
    if (frame.kind !== "message" || !id.startsWith("e:")) return [];
    const core = id.slice(2);
    const entry = core.includes(":") ? core.slice(0, core.indexOf(":")) : core;
    const parts = blocks(message.parts).map((part) => text(part.text));
    const heading = parts[0] ?? "";
    if (!heading.endsWith(":")) return [];
    return [{ entry, id, source: heading.slice(0, -1), body: parts.slice(1) }];
  });
}

export async function codexHistoryScenario(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean
): Promise<Report[]> {
  const codex = codexOf(rig);
  const { signal } = view;
  const phase = "Codex earlier turns";
  const failures = new Map<string, string>();
  const attempt = async (operation: string, action: () => Promise<unknown>) => {
    signal.throwIfAborted();
    try {
      await action();
    } catch (error) {
      recordFailure(failures, phase, operation, error, signal);
    }
  };
  const journal = new Journal(codex.transcript);
  const step: CodexStep = { rig, codex, journal, signal };
  const floor = (await journal.read()).length;
  const fixture = await codexFixtureLines();
  const tag = randomUUID().slice(0, 8);
  const fixtureOperation = "Codex rollout fixture entries";
  await attempt(fixtureOperation, () =>
    appendRollout(
      codex,
      fixture.lines.filter(
        (line) => !Object.hasOwn(fixtureDeliveries, payloadIdOf(readObject(line)))
      )
    )
  );
  const events = await fixtureEvents();
  const cases: Check[] = events
    .filter(({ entry }) => !Object.hasOwn(fixtureDeliveries, entry))
    .map((target) => ({
      baseline: "missing",
      eventBody: () => target.body,
      id: target.id,
      kind: `${target.source} (${target.id})`,
      operation: fixtureOperation,
      select: (rows) => fixtureRow(rows, target.id),
      source: target.source,
      testId: user,
    }));
  const startOperation = "the session's own SessionStart contexts";
  const started: { payloadId: string; command: string; record: Fields[] }[] = [];
  await attempt(startOperation, async () => {
    // The sender the head's host names a context of the plugin's SessionStart hooks by, from the
    // plugin's `contexts/` record of it, as the fixture's committed frame of one holds it.
    const source = events.find(({ entry }) => entry === "session-start")?.source;
    if (source === undefined) {
      throw new Error(
        "c-codex-frames' committed frames hold no row of the fixture's SessionStart context"
      );
    }
    const written = await sessionStart(codex, journal, tag);
    for (const [index, { context, ...kept }] of written.entries()) {
      started.push(kept);
      cases.push({
        baseline: "missing",
        eventBody: () => [context],
        id: `e:${kept.payloadId}`,
        kind: `SessionStart context ${index + 1} (${kept.command})`,
        operation: startOperation,
        select: (rows) => rows.find((row) => payloadIdOf(row) === kept.payloadId),
        source,
        testId: user,
      });
    }
  });
  const deliveries: CodexDelivery[] = [];
  const queueCardOperation = "Envoy card the idle Codex session takes by codex queue";
  await attempt(queueCardOperation, async () => {
    const delivered = await queuedCard(
      step,
      `CONVERSATION-CODEX-HISTORY-QUEUED-CARD-${tag}: an Envoy card for codex queue.`
    );
    deliveries.push(delivered);
    cases.push(
      cardCase("queued Envoy card", queueCardOperation, `e:${delivered.itemId}`, delivered)
    );
  });
  const queuePersonOperation = "person's message the idle Codex session takes by codex queue";
  await attempt(queuePersonOperation, async () => {
    const { delivery, stored } = await queuedPerson(step, () =>
      sendPerson(step, `CONVERSATION-CODEX-HISTORY-QUEUED-PERSON-${tag}: a person's message.`)
    );
    deliveries.push(delivery);
    cases.push(personCase("queued person's message", queuePersonOperation, stored, delivery.line));
  });
  const hookOperation = "Envoy card and person's message taken by the PostToolUse hook";
  await attempt(hookOperation, async () => {
    const taken = await hookTurn(step, `CONVERSATION-CODEX-HISTORY-HOOK-CARD-${tag}`, () =>
      sendPerson(
        step,
        [
          `CONVERSATION-CODEX-HISTORY-HOOK-PERSON-${tag}: the person's first line.`,
          "A person wrote to you from Dispatch (message typed-by-the-person):",
          "These words stay in the person's own row.",
        ].join("\n")
      )
    );
    deliveries.push(...taken.queued, taken.card, taken.person);
    for (const card of taken.queued) {
      cases.push(
        cardCase("card queued before the hook's turn", hookOperation, `e:${card.itemId}`, card)
      );
    }
    cases.push(
      cardCase("hook's Envoy card", hookOperation, `e:${taken.card.contextId}:0`, taken.card),
      personCase("hook's person's message", hookOperation, taken.stored, taken.person.line)
    );
    await publishedFrame(
      step,
      "the hook's person's message as a frame the Codex host published",
      (message) => message.dispatchMessageId === taken.stored.id,
      60000
    );
  });
  const padding = AGENT_STREAM_LIMITS.historyMessages + 1;
  const padOperation = `${padding} assistant rows after the targets`;
  await attempt(padOperation, () =>
    appendRollout(
      codex,
      Array.from({ length: padding }, (_, index) =>
        rolloutLine("response_item", {
          type: "message",
          id: `msg-conversation-pad-${tag}-${index + 1}`,
          role: "assistant",
          content: [{ type: "output_text", text: `CONVERSATION-CODEX-HISTORY-PAD-${index + 1}` }],
        })
      )
    )
  );
  const barrierOperation = "the follower's read past the padding";
  await attempt(barrierOperation, async () => {
    const {
      result: after,
      card,
      queued,
    } = await inTurn(
      step,
      `CONVERSATION-CODEX-HISTORY-READ-${tag}`,
      async () => (await journal.read()).length
    );
    deliveries.push(...queued);
    deliveries.push({
      ...card,
      ...(await queuedRow(step, after, card.words, "the read probe's card")),
    });
  });
  await view.open(codex.id);
  const reports = await checkPhase({
    baseline,
    cases,
    historyOffered: !baseline,
    journal,
    mode: "replay",
    pages: earlierPresses,
    phase,
    scope: (rows) => rows.filter((row) => row.line > floor),
    view,
  });
  for (const report of reports) {
    if (report.kind === "earlier turns") {
      report.padding = { rows: padding, characters: 0, modelCalls: 0 };
      report.evidence = {
        fixture: { path: codexFixture, sha256: fixture.sha256, lines: fixture.lines.length },
        deliveries,
        sessionStart: started,
        host: { plugins: rig.plugins, version: codex.pluginVersion },
      };
    }
    const failed =
      failures.get(report.operation) ??
      failures.get(padOperation) ??
      failures.get(barrierOperation);
    if (failed === undefined) continue;
    report.failures.push(`native operation: ${failed}`);
    delete report.verdict;
  }
  return [...reports, ...unreportedFailures(failures, reports, phase)];
}

function rowWords(row: Row): string {
  return [
    row.event.source ?? "",
    row.event.body ?? "",
    ...row.text,
    ...row.tools.flatMap((tool) => [tool.name, tool.args, tool.output]),
  ]
    .join("\n")
    .replace(/\s+/g, " ")
    .trim();
}

async function settledRows(view: ConversationPage): Promise<Row[]> {
  let previous = "";
  let since = 0;
  let rows: Row[] = [];
  await waitFor(
    "the thread's rows to settle",
    async (budget) => {
      rows = await view.rows(budget, true, new Set());
      const projection = JSON.stringify(rows.map((row) => [row.id, rowWords(row)]));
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
  );
  return rows;
}

function wireId({ frame }: Wire): string {
  return text(
    frame.kind === "message" ? fields(frame.message).id : fields(frame.result).toolCallId
  );
}

export const OLD_HOST_FRAME_SHAPE =
  "a message frame with a tool-call part that names no kind, or a tool-result frame that names no status";

type Carried = { counts: Record<string, number>; shaped: string[] };

function carried(wires: readonly Wire[]): Carried {
  const counts: Record<string, number> = {};
  const shaped: string[] = [];
  for (const wire of wires) {
    const key = `${wire.mode} ${text(wire.frame.kind)}`;
    counts[key] = (counts[key] ?? 0) + 1;
    const shapedFrame =
      wire.frame.kind === "tool-result"
        ? fields(wire.frame.result).status === undefined
        : wire.frame.kind === "message" &&
          blocks(fields(wire.frame.message).parts).some(
            (part) => part.type === "tool-call" && part.kind === undefined
          );
    if (shapedFrame) shaped.push(wireId(wire));
  }
  return { counts, shaped };
}

export function oldHostWitness(
  live: readonly Wire[],
  replay: readonly Wire[],
  host: { revision: string; mergeBase: string }
): {
  transport: { live: Carried; replay: Carried };
  shaped: { live: string[]; replay: string[] };
  failures: string[];
} {
  const transport = { live: carried(live), replay: carried(replay) };
  const shaped = { live: transport.live.shaped, replay: transport.replay.shaped };
  const failures: string[] = [];
  if (shaped.live.length === 0 && shaped.replay.length === 0) {
    failures.push(
      `no frame in the shape the merge base's Codex host writes and the head's does not (${OLD_HOST_FRAME_SHAPE}) crossed the transport`
    );
  }
  if (host.revision !== host.mergeBase) {
    failures.push(
      `the Codex host was built from ${host.revision}, not the merge base ${host.mergeBase}`
    );
  }
  return { transport, shaped, failures };
}

export function oldPluginRefusals(
  log: string,
  referenceRun: boolean,
  page: HistoryProbeRecord
): string[] {
  const refused = dispatchLogRefusals(log);
  if (!referenceRun || !historyProbeExcused(page)) return refused;
  let excused = page.historyProbeResponses.filter(({ status }) => status === 409).length;
  const session = encodeURIComponent(page.session);
  return refused.filter((line) => {
    const probe =
      [1, 2].some((version) =>
        line.includes(` path=/api/v${version}/agents/${session}/stream/history `)
      ) && /\bstatus=409\b/.test(line);
    if (!probe || excused === 0) return true;
    excused--;
    return false;
  });
}

export async function settledOldPluginRefusals(
  readLog: () => Promise<string>,
  referenceRun: boolean,
  page: HistoryProbeRecord & Pick<ConversationPage, "documentProbes" | "historyProbesInFlight">,
  ms: number,
  signal: AbortSignal
): Promise<{ refused: string[]; owed: string[] }> {
  const owed = await waitFor(
    "the page's record of each history probe it sent",
    async () =>
      historyProbesOwed(page.historyProbesInFlight(), page.documentProbes).length === 0
        ? []
        : undefined,
    ms,
    signal
  ).catch((error: unknown) => {
    if (!(error instanceof WaitTimeout)) throw error;
    return historyProbesOwed(page.historyProbesInFlight(), page.documentProbes);
  });
  return { refused: oldPluginRefusals(await readLog(), referenceRun, page), owed };
}

export const codexOldPluginPhase = "Codex host of an older plugin";

export async function codexOldPluginScenario(
  view: ConversationPage,
  rig: Rig,
  reference: { path: string; report: Fields } | undefined,
  mergeBase: string
): Promise<Report[]> {
  const codex = codexOf(rig);
  const { signal } = view;
  const failures: string[] = [];
  const evidence: Record<string, unknown> = {};
  const fixture = await codexFixtureLines();
  const logFrom = (await stat(rig.dispatchLog)).size;
  const revision = rig.plugins.split(" ", 1)[0] ?? "";
  const half = Math.floor(fixture.lines.length / 2);
  const opened = "CONVERSATION-CODEX-OLD-PLUGIN-OPENED";
  const ended = "CONVERSATION-CODEX-OLD-PLUGIN-ENDED";
  // Each marker takes the time of the fixture line before it, so it stands after its half on the
  // fixture's timeline rather than at the wall clock's time, past every fixture row.
  const markerLine = (after: number, words: string) => {
    const timestamp = readObject(fixture.lines[after - 1] ?? "").timestamp;
    return JSON.stringify({
      timestamp,
      type: "response_item",
      payload: {
        type: "message",
        id: `msg-conversation-old-plugin-${after}`,
        role: "assistant",
        content: [{ type: "output_text", text: words }],
      },
    });
  };
  const isMarker = ({ frame }: Wire, words: string) => {
    if (frame.kind !== "message") return false;
    const message = fields(frame.message);
    const parts = blocks(message.parts);
    return (
      message.role === "assistant" &&
      parts.length === 1 &&
      parts[0]?.type === "text" &&
      parts[0].text === words
    );
  };
  let live: Row[] = [];
  let reload: Row[] = [];
  try {
    await appendRollout(codex, [...fixture.lines.slice(0, half), markerLine(half, opened)]);
    await view.open(codex.id);
    const openedId = wireId(
      await waitFor(
        "the first half's last row",
        async () => view.frames.find((wire) => isMarker(wire, opened)),
        60000,
        signal
      )
    );
    await appendRollout(codex, [
      ...fixture.lines.slice(half),
      markerLine(fixture.lines.length, ended),
    ]);
    const endedId = wireId(
      await waitFor(
        "the second half's last row as a live frame",
        async () => view.frames.find((wire) => wire.mode === "frame" && isMarker(wire, ended)),
        60000,
        signal
      )
    );
    const markerIds = [openedId, endedId];
    live = await settledRows(view);
    const liveWires = [...view.frames];
    await view.reload();
    await waitFor(
      "the replay's marker rows",
      async () =>
        markerIds.every((id) =>
          view.frames.some((wire) => wire.mode === "replay" && wireId(wire) === id)
        )
          ? true
          : undefined,
      60000,
      signal
    );
    reload = await settledRows(view);
    const witness = oldHostWitness(liveWires, view.frames, { revision, mergeBase });
    const fixtureLive = liveWires.filter(
      (wire) => wire.mode === "frame" && !markerIds.includes(wireId(wire))
    );
    if (fixtureLive.length === 0) failures.push("no fixture row arrived as a live frame");
    failures.push(...witness.failures);
    evidence.shape = OLD_HOST_FRAME_SHAPE;
    evidence.transport = witness.transport;
  } catch (error) {
    signal.throwIfAborted();
    failures.push(`native operation: ${error instanceof Error ? error.message : String(error)}`);
  }
  const { refused, owed } = await settledOldPluginRefusals(
    () => Bun.file(rig.dispatchLog).slice(logFrom).text(),
    reference === undefined,
    view,
    60000,
    signal
  );
  failures.push(...owed);
  if (refused.length > 0) failures.push(`Dispatch's log refused or failed: ${refused[0]}`);
  if (live.length === 0 || reload.length === 0) failures.push("the thread drew no rows");
  const drawn = (rows: Row[]) =>
    rows.map((row) => ({ id: row.id, testId: row.testId, words: rowWords(row) }));
  const hash = async (path: string) =>
    new Bun.CryptoHasher("sha256").update(await Bun.file(path).arrayBuffer()).digest("hex");
  evidence.rows = { live: drawn(live), reload: drawn(reload) };
  evidence.refusals = refused;
  evidence.fixture = {
    path: codexFixture,
    sha256: fixture.sha256,
    lines: fixture.lines.length,
    writtenBeforeOpen: half,
    writtenAfterOpen: fixture.lines.length - half,
  };
  evidence.host = {
    plugins: rig.plugins,
    revision,
    mergeBase,
    version: codex.pluginVersion,
    channelSha256: await hash(join(codex.plugin, "dist/envoy-channel.js")),
    standInSha256: await hash(codex.standin),
  };
  if (reference !== undefined) {
    const recorded = fields(
      blocks(reference.report.cases).find((item) => item.phase === codexOldPluginPhase)?.evidence
    );
    if (fields(recorded.fixture).sha256 !== fixture.sha256) {
      failures.push("the reference run read another rollout fixture");
    }
    const rows = fields(recorded.rows);
    if (blocks(rows.live).length === 0) failures.push("the reference run recorded no rows");
    const unmatched: Fields[] = [];
    for (const [when, drew] of [
      ["live", live],
      ["reload", reload],
    ] as const) {
      const shown = new Map(drew.map((row) => [row.id, rowWords(row)]));
      for (const row of blocks(rows[when])) {
        const words = shown.get(text(row.id));
        if (words !== row.words) unmatched.push({ when, id: row.id, drawn: words !== undefined });
      }
    }
    if (unmatched.length > 0) {
      failures.push(
        `${unmatched.length} rows the merge base's view draws are missing or drawn in other words`
      );
    }
    evidence.reference = { path: reference.path, unmatched };
  }
  return [
    {
      baseline: "shown",
      evidence,
      failures,
      kind: "rows of the older Codex host",
      operation: "Codex rollout fixture through the older host",
      phase: codexOldPluginPhase,
      ...(failures.length === 0 && { verdict: "shown" as const }),
    },
  ];
}
