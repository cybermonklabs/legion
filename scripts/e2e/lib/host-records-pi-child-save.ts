import assert from "node:assert/strict";
import { randomInt, randomUUID } from "node:crypto";
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { whileHeld } from "./host-records-pi-kill-in-save";
import {
  asJsonl,
  piEntries,
  piRecords,
  piRows,
  piTag,
  saysItMayBeARepeat,
  teamTopic,
} from "./host-records-pi-rows";
import { watchForPiRow } from "./host-records-pi-sql-row-watch";
import type { PiScenarios } from "./host-records-pi-scenarios";
import {
  type Json,
  DeadlineError,
  jsonl,
  matching,
  present,
  record,
  Refusal,
  rowText,
  text,
  until,
} from "./host-records-runtime";

const DONE_BEFORE_THE_SAVE =
  "Envoy was answered done for a task subagent's mail before the subagent's own save was confirmed";
const SHOWN_AGAIN = "The parent was told again of a message whose notice was already saved";
const NOT_TOLD_ONCE =
  "The task child was not told exactly once that its own store had given no answer for a minute";
const NOT_TOLD_OF_ITS_RETURN =
  "The task child was not told exactly once that its store answers again";
const TOLD_OF_ITS_RETURN_TOO_EARLY =
  "The task child was told that its store answers again while that store gave no answer";
const NO_SECOND_COPY =
  "The task child did not get a second copy of the message whose line it had saved and not answered";
const NO_REPEAT_LINE =
  "The second copy of a line without an answer did not come once with the line that it may be a repeat";
const COPY_DONE_BEFORE_THE_SAVE =
  "A new copy of a task subagent's mail was answered done before the save of its first copy was confirmed";
const NOTICE_STARTED_A_TURN = "A notice about the task child's store started a turn";
const TOLD_TOO_EARLY =
  "The task child was told of its store before that store had given no answer for a minute";
const SHOWN_BEFORE_ITS_CLOSE =
  "The message came to the task child a second time before the idle child was closed";
const UNAVAILABLE = "notice: Envoy inbound unavailable";
const RESTORED = "notice: Envoy inbound restored";
const HOLD = "scripts/e2e/lib/host-records-pi-child-save-hold.ts";
const MODEL = "anthropic/claude-haiku-4-5";
const QUIET_MS = 5_000;
// The product's limit: a task child is told of its store once that store has given no answer for this long.
const TOLD_AFTER_MS = 60_000;
// How long the driver waits to see that notice before it goes on. The child must have been told by then.
const NOTICE_MS = 2 * TOLD_AFTER_MS;
// How long the driver keeps the save unanswered after the notice. It is longer than two of the plugin's own waits
// for one save (10 seconds each), so a notice for each failed save would show again. It is no limit of the product.
const LONG_MS = 25_000;
// How long an idle task child stays in memory in the repeat schedule.
export const PARK_MS = 10_000;
const SETTLE_MS = 180_000;
const FILE_CUT_TRIES = 12;

interface Step {
  readonly tool: string;
  readonly input: Json;
}

interface Child {
  readonly session: string;
  readonly address: string;
  readonly path: string;
}

export interface Mail {
  readonly words: string;
  readonly topic: string;
  readonly envelope: Json;
  /** Its place in Envoy's stream. A copy that is published again has a place of its own. */
  readonly sequence: number;
  readonly floor: number;
}

export interface Run {
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly sibling: { readonly child: Child; readonly script: ChildScript; readonly topic: string };
  readonly script: ChildScript;
  readonly child: Child;
  readonly dir: string;
}

/** A fault of one message's own save. `tries` counts only saves carrying that message. */
interface Fault {
  readonly tries: () => Promise<number>;
  readonly end: () => Promise<void>;
}

interface Stage {
  readonly name: "refused" | "unanswered" | "unanswered-for-long";
  readonly topics: readonly string[];
  /** How long the fault holds before the copy: from the save, or from the notice in the long stage. */
  readonly quietMs: number;
}

const parts = (message: Json): Json[] => (Array.isArray(message.content) ? message.content : []);
const toolUses = (messages: readonly Json[]): Json[] =>
  messages.flatMap(parts).filter((part) => part.type === "tool_use");
const quoted = (value: string): string => `'${value.replaceAll("'", "''")}'`;
/** The user texts of one model request that hold these words, one for each copy. */
const copies = (messages: readonly Json[], words: string): string[] =>
  messages
    .filter(({ role }) => role === "user")
    .flatMap(({ content }) =>
      typeof content === "string" ? [content] : (content as Json[]).map((part) => text([part]))
    )
    .filter((each) => each.includes(words));

function selectedStorage(): "file" | "sql" {
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  if (storage !== "file" && storage !== "sql")
    throw new Refusal(
      `Pi child proofs need HOST_RECORDS_PI_STORAGE=file or sql, not ${JSON.stringify(storage)}`
    );
  return storage;
}

/** The scripted model of the subagent. It asks for each step's tool once; every other request goes on unchanged. */
class ChildScript {
  readonly url: string;
  readonly asked = new Set<string>();
  /** Words whose first copy gets no answer: a request that holds one copy of them fails, and one with two goes on. */
  readonly failing = new Set<string>();
  /** Words whose copies all get no answer: each request that holds one or more of them fails. */
  readonly unanswered = new Set<string>();
  private readonly conversations: Json[][] = [];
  constructor(
    readonly door: string,
    readonly childMark: string,
    readonly parentMark: string,
    readonly steps: readonly Step[],
    readonly evidence: string
  ) {
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.answer(request),
    });
    server.unref();
    this.url = `http://127.0.0.1:${server.port}`;
  }
  private async answer(request: Request): Promise<Response> {
    const { pathname, search } = new URL(request.url);
    if (request.method !== "POST") return new Response("Not a Messages request", { status: 404 });
    const body = await request.text();
    const sent = pathname.endsWith("/messages") ? this.scripted(body) : body;
    // Oh My Pi does not try a request again that the model's service calls invalid.
    if (sent === undefined)
      return Response.json(
        {
          type: "error",
          error: {
            type: "invalid_request_error",
            message: "host-records refuses this request of the task subagent",
          },
        },
        { status: 400 }
      );
    return fetch(`${this.door}${pathname}${search}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: sent,
      signal: request.signal,
    });
  }
  /** The request to pass on, or `undefined` for one that the model must refuse. */
  private scripted(body: string): string | undefined {
    const input = JSON.parse(body) as Json;
    const messages: Json[] = input.messages ?? [];
    const said = JSON.stringify(messages);
    if (!said.includes(this.childMark) || said.includes(this.parentMark)) return body;
    this.conversations.push(messages);
    const called = new Set(toolUses(messages).map(({ name }) => name));
    const step = this.steps.find(({ tool }) => !called.has(tool));
    const isOffered = (input.tools ?? []).some(({ name }: Json) => name === step?.tool);
    const isRefused =
      [...this.failing].some((words) => copies(messages, words).length === 1) ||
      [...this.unanswered].some((words) => copies(messages, words).length > 0);
    record(this.evidence, { at: Date.now(), step: step?.tool, isOffered, isRefused, messages });
    if (isRefused) return undefined;
    if (step === undefined || !isOffered) return body;
    this.asked.add(step.tool);
    const content = `HOST-RECORDS-TOOL:${step.tool}:${JSON.stringify(step.input)}`;
    return JSON.stringify({ ...input, messages: [{ role: "user", content }] });
  }
  result(tool: string): string | undefined {
    for (const messages of this.conversations) {
      const ids = new Set(toolUses(messages).flatMap(({ id, name }) => (name === tool ? [id] : [])));
      const found = messages
        .flatMap(parts)
        .find((part) => part.type === "tool_result" && ids.has(part.tool_use_id));
      if (found !== undefined) return text(found.content);
    }
    return undefined;
  }
  /** The most times that one request of the subagent's model held the message. */
  heard(words: string): number {
    return Math.max(0, ...this.conversations.map((messages) => copies(messages, words).length));
  }
  /** Whether the subagent's model got a copy of the message that says it may be a repeat. */
  heardAsARepeat(words: string): boolean {
    return this.conversations.some((messages) => copies(messages, words).some(saysItMayBeARepeat));
  }
}

export async function journalAt(host: PiHost, path: string): Promise<string> {
  if (host.storage === "file") return present(path);
  const rows = await host.sql(
    `select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path=${quoted(path)} union all select 1,start_offset,content from public.omp_session_files_parts where path=${quoted(path)}) p order by kind,start_offset) t`
  );
  return rows.map(({ content }) => content).join("");
}

/** The real journal whose own header names the task child, or `undefined` while there is none. */
async function childPath(host: PiHost, session: string): Promise<string | undefined> {
  let paths: readonly string[];
  if (host.storage === "file") {
    const { pid } = await host.state();
    const installed = holdEvents(host).filter(
      (event) => event.pid === pid && event.session === session && event.step === "installed"
    );
    paths = [...new Set(installed.flatMap(({ path }) => (typeof path === "string" ? [path] : [])))];
  } else {
    const stem = (await host.sqlTranscriptPath()).replace(/\.jsonl$/, "/");
    const rows = await host.sql(
      `select row_to_json(t) from (select path from public.omp_session_files where starts_with(path,${quoted(stem)}) and right(path,6)='.jsonl') t`
    );
    paths = rows.map(({ path }) => path);
  }
  const own: string[] = [];
  for (const path of paths) {
    const header = jsonl(await journalAt(host, path)).find(({ type }) => type === "session");
    if (header?.id === session) own.push(path);
  }
  if (own.length > 1)
    throw new Refusal(
      `Pi child save setup not reached: observed ${own.length} real ${host.storage} journals of ${session}`
    );
  return own[0];
}

export async function childRows({ host, child }: Pick<Run, "host" | "child">, words: string): Promise<Json[]> {
  const raw = await journalAt(host, child.path);
  return matching(asJsonl(piRows(raw, child.session)), child.session, words);
}

/** The stored line of one copy of a message, and what the child's model answered after it and before the next copy. */
export async function storedTurn(
  { host, child }: Pick<Run, "host" | "child">,
  words: string,
  copy = 0
): Promise<{ readonly row: Json; readonly answers: readonly Json[] } | undefined> {
  const entries = jsonl(await journalAt(host, child.path));
  const rows = await childRows({ host, child }, words);
  const row = rows[copy];
  if (row === undefined) return undefined;
  const at = entries.findIndex(({ id }) => id === row.uuid);
  if (at < 0) return undefined;
  const after = rows[copy + 1];
  const next = after === undefined ? -1 : entries.findIndex(({ id }) => id === after.uuid);
  const answers = entries
    .slice(at + 1, next < 0 ? undefined : next)
    .filter((entry) => entry.type === "message" && entry.message?.role === "assistant");
  return { row, answers };
}

const isCompleted = ({ message }: Json): boolean =>
  message?.role === "assistant" &&
  message.stopReason === "stop" &&
  text(message.content).trim().length > 0;

interface FinishedTask {
  readonly path: string;
  readonly answer: Json;
  readonly job: Json;
}

/**
 * The end of a child's scripted task, as the program saved it. The parent's journal holds the host's
 * own result of that task, and the child's journal holds a completed answer after its last tool.
 * Oh My Pi gives these children no `yield` tool (`task.structured` is off), so that answer ends the task.
 */
async function finishedTask(
  host: PiHost,
  name: string,
  session: string,
  lastTool: string
): Promise<FinishedTask | undefined> {
  const job = piEntries(await host.journal())
    .filter(({ type, customType }) => type === "custom_message" && customType === "async-result")
    .flatMap(({ details }) => (details?.jobs ?? []) as Json[])
    .find(({ type, agentId }) => type === "task" && agentId === name);
  if (job === undefined) return undefined;
  if (job.status !== "completed")
    throw new Refusal(`Oh My Pi ended the task of ${name} as ${JSON.stringify(job.status)}`);
  const path = await childPath(host, session);
  if (path === undefined) return undefined;
  const entries = piEntries(await journalAt(host, path));
  const toolAt = entries.findLastIndex(
    ({ message }) => message?.role === "toolResult" && message.toolName === lastTool
  );
  const answer = toolAt < 0 ? undefined : entries.slice(toolAt + 1).find(isCompleted);
  return answer === undefined ? undefined : { path, answer, job };
}

export async function completedChildAnswer(run: Run, mail: Mail, copy = 0): Promise<void> {
  const answer = await until(
    `a completed assistant answer after ${mail.words} in the child's stored journal`,
    async () => (await storedTurn(run, mail.words, copy))?.answers.find(isCompleted),
    SETTLE_MS
  ).catch((error: unknown) => {
    if (!(error instanceof DeadlineError)) throw error;
    throw new Refusal(
      `Pi child save repeat premise not reached: no completed assistant answer after ${mail.words}; no repeat verdict: ${error}`
    );
  });
  record(join(run.dir, "child-save.jsonl"), {
    stage: "completed-answer-premise",
    storage: run.host.storage,
    child: run.child,
    words: mail.words,
    copy,
    answer,
  });
}

/** PostgreSQL refuses one message in the named child's journal, and no other session's save. */
async function refuseSave({ host, child }: Run, words: string): Promise<Fault> {
  const name = `host_records_child_${randomInt(1, 2 ** 31)}`;
  const tries = `public.${name}_tries`;
  const carries = `position(${quoted(words)} in new.content) > 0`;
  const each = `before insert or update on public.omp_session_files`;
  const action = `for each row execute function public.${name}()`;
  await host.sql(
    `create sequence ${tries}; create function public.${name}() returns trigger language plpgsql as $$ begin if new.path = ${quoted(child.path)} and (${carries}) then perform nextval('${tries}'); raise exception 'host-records refuses this save of the task subagent'; end if; return new; end $$; create trigger ${name} ${each}_parts ${action}; create trigger ${name} ${each} ${action}`
  );
  return {
    // A sequence keeps its count when the transaction that moved it is refused.
    tries: async () => {
      const [row] = await host.sql(
        `select json_build_object('tries', case when is_called then last_value else 0 end) from ${tries}`
      );
      return row?.tries ?? 0;
    },
    end: async () => {
      await host.sql(`drop function public.${name}() cascade; drop sequence ${tries}`);
    },
  };
}

export function holdEvents(host: PiHost): Json[] {
  return jsonl(present(join(host.root, "proof", "child-save-hold.jsonl")));
}

/** Each time since `floor` that the running program gave these words to the child's conversation. */
export const exposuresOf = ({ host, child }: Run, words: string, floor: number): Json[] =>
  holdEvents(host)
    .slice(floor)
    .filter(
      (event) =>
        event.step === "message-end" &&
        event.session === child.session &&
        JSON.stringify(event.message?.content).includes(words)
    );

/** Whether a line is the plugin's own notice of one kind, and not mail. */
const isNotice = ({ customType, content, details }: Json, kind: string): boolean =>
  customType === "envoy-message" && details?.localNotice === true && text(content).includes(kind);

const noticesIn = (raw: string, ...kinds: readonly string[]): Json[] =>
  piEntries(raw).filter(
    (entry) => entry.type === "custom_message" && kinds.some((kind) => isNotice(entry, kind))
  );

/** A stored line's own time. For a custom message, Oh My Pi keeps the time at which it was sent. */
const stampOf = ({ timestamp }: Json): number => Date.parse(timestamp);

/**
 * The notices of one kind that extensions saw reach the child's conversation since `floor`.
 * A notice for the child's next turn can be stored with no such event, or stored only at that turn.
 */
const toldSince = ({ host, child }: Run, kind: string, floor: number): Json[] =>
  holdEvents(host)
    .slice(floor)
    .filter(
      ({ step, session, message }) =>
        step === "message-end" && session === child.session && isNotice(message, kind)
    );

/** The stored notices about a store: the child's by kind, and either kind in the other two journals. */
interface Notices {
  readonly child: readonly Json[];
  readonly childRestored: readonly Json[];
  readonly parent: readonly Json[];
  readonly sibling: readonly Json[];
}

async function storedNotices({ host, child, sibling }: Run): Promise<Notices> {
  const own = await journalAt(host, child.path);
  return {
    child: noticesIn(own, UNAVAILABLE),
    childRestored: noticesIn(own, RESTORED),
    parent: noticesIn(await host.journal(), UNAVAILABLE, RESTORED),
    sibling: noticesIn(await journalAt(host, sibling.child.path), UNAVAILABLE, RESTORED),
  };
}

const noticesSince = (before: Notices, now: Notices): Notices => ({
  child: now.child.slice(before.child.length),
  childRestored: now.childRestored.slice(before.childRestored.length),
  parent: now.parent.slice(before.parent.length),
  sibling: now.sibling.slice(before.sibling.length),
});

function assertNobodyElseTold({ parent, sibling }: Notices): void {
  assert.equal(parent.length, 0, "The parent was told of its child's store");
  assert.equal(sibling.length, 0, "Another task child was told of this child's store");
}

/** A notice waits for the child's next turn, so until then its model has read only the earlier ones. */
function noticeTurns({ script }: Run, before: Notices, route: string): string[] {
  const read = [
    ["unavailable", script.heard(UNAVAILABLE) > before.child.length],
    ["restored", script.heard(RESTORED) > before.childRestored.length],
  ] as const;
  return read.flatMap(([kind, isRead]) => (isRead ? [`${NOTICE_STARTED_A_TURN} (${kind}, ${route})`] : []));
}

/** After a real turn, one request of the child's model holds each stored notice once. */
function assertNoticesRead({ script }: Run, stored: Notices): void {
  for (const [kind, notices] of [
    [UNAVAILABLE, stored.child],
    [RESTORED, stored.childRestored],
  ] as const)
    assert.equal(
      script.heard(kind),
      notices.length,
      `The task child's model did not read each of these notices once: ${kind}`
    );
}

async function requireHold(run: Run): Promise<void> {
  const { pid } = await run.host.state();
  const events = holdEvents(run.host).filter((event) => event.pid === pid);
  for (const session of [run.host.id, run.child.session, run.sibling.child.session]) {
    if (
      events.some((event) => event.step === "no-function" && event.session === session) ||
      !events.some((event) => event.step === "installed" && event.session === session)
    )
      throw new Refusal(
        `Pi child save setup not reached: flushSyncThenConfirm was not installed for ${session} in program ${pid}`
      );
  }
}

/** The intercepted confirmation names one message already in the child's in-memory branch. */
async function holdAnswer(
  run: Run,
  words: string,
  mode: "refused" | "unanswered" = "unanswered"
): Promise<Fault> {
  await requireHold(run);
  const { host, child } = run;
  const file = join(host.root, "proof", "child-save-hold");
  const floor = holdEvents(host).length;
  writeFileSync(`${file}.next`, JSON.stringify({ session: child.session, words, mode }), { mode: 0o600 });
  renameSync(`${file}.next`, file);
  return {
    tries: async () =>
      holdEvents(host)
        .slice(floor)
        .filter(
          (event) =>
            event.step === (mode === "refused" ? "refused" : "asked") &&
            event.session === child.session &&
            event.words === words &&
            (mode !== "refused" || event.injected === true)
        ).length,
    end: async () => rmSync(file, { force: true }),
  };
}

function noReopenedChildren(run: Run, pid: number): Json {
  const installed = holdEvents(run.host).filter(
    (event) => event.pid === pid && event.step === "installed"
  );
  if (!installed.some((event) => event.session === run.host.id))
    throw new Refusal(`Pi ended child setup not reached: the observer has no parent installation in ${pid}`);
  const children = new Set([run.child.session, run.sibling.child.session]);
  const reopened = installed.filter((event) => children.has(event.session));
  if (reopened.length > 0)
    throw new Refusal(`Pi ended child setup not reached: a former task child reopened in ${pid}`);
  return { pid, installed, reopened };
}

function parentNotice(rows: readonly Json[], words: string): void {
  assert.equal(rows.length, 1, "The ended-child message did not get one parent notice");
  const content = rows[0]!.message?.content;
  assert(typeof content === "string" && content.includes(words), "The parent notice lost the child's mail");
  assert(
    content.includes("mail that a subagent did not take"),
    "The parent was not told that the mail belonged to a subagent"
  );
}

function endedCompletion(rows: readonly Json[]): void {
  assert.equal(rows.length, 1, "No one completion record of an ended-child message");
  assert.equal(rows[0]!.payload.confirmation, "confirmed", "The ended-child completion is not confirmed");
  assert.equal(rows[0]!.payload.outcome.kind, "passed-over", "The ended-child completion has another outcome");
  assert.equal(rows[0]!.payload.outcome.shown, false, "The completion claims that the ended child saw its mail");
}

export async function post(
  { scenarios, host }: Pick<Run, "scenarios" | "host">,
  topic: string,
  words: string,
  additions: Json = {}
): Promise<Mail> {
  const floor = scenarios.relay.deliveries.length;
  const { envelope, ack } = await scenarios.relay.publish(host.id, words, additions, topic);
  return { words, topic, envelope, sequence: ack.seq, floor };
}

/** The deliveries of a message from its own place in the stream, so none of a copy published again. */
export function deliveriesOf(
  { scenarios, host }: Pick<Run, "scenarios" | "host">,
  { sequence, floor }: Mail
): Json[] {
  const { relay } = scenarios;
  if (relay.failure) throw relay.failure;
  return relay.deliveries
    .slice(floor)
    .filter(
      ({ session, headers }) =>
        session === host.id && Number([headers["Envoy-Stream-Seq"]].flat()[0]) === sequence
    );
}

const withAnswers = (run: Run, mail: Mail): Json[] =>
  deliveriesOf(run, mail).map((delivery) => ({
    delivery,
    answers: run.scenarios.relay.answers(delivery),
  }));

export const doneFor = (run: Pick<Run, "scenarios" | "host">, mail: Mail): Json | undefined =>
  deliveriesOf(run, mail).find((delivery) =>
    run.scenarios.relay.answers(delivery).some(({ data }) => data === "done")
  );

/** The same message once more, at a new place in the stream. */
export const copyOf = (
  run: Pick<Run, "scenarios" | "host">,
  { topic, words, envelope }: Mail
): Promise<Mail> =>
  post(run, topic, words, envelope);

const copySettled = (run: Run, copy: Mail): Promise<Json> =>
  until(
    `Envoy to be answered done for the copy of ${copy.words}`,
    () => doneFor(run, copy),
    SETTLE_MS
  );

export async function savedOnce(run: Run, mail: Mail): Promise<void> {
  await until(
    `Envoy to be answered done for ${mail.words}, whose subagent can save`,
    () => doneFor(run, mail),
    SETTLE_MS
  );
  assert.equal(
    (await childRows(run, mail.words)).length,
    1,
    `At its done answer the subagent's journal did not hold this message exactly once: ${mail.words}`
  );
}

async function parentSaves({ scenarios, host }: Run, name: string): Promise<Json> {
  const words = piTag(name);
  const delivery = await scenarios.send(host, words);
  await scenarios.relay.done(delivery);
  const completion = await scenarios.committed(host, delivery);
  assert.equal((await scenarios.rows(host, words)).length, 1);
  await until("the parent's model to read its mail while the child's fault holds", () =>
    scenarios.door.requests(words).length > 0 ? true : undefined
  );
  return { words, completion: completion.id, modelRequests: scenarios.door.requests(words).length };
}

interface OtherMail {
  readonly parent: Json;
  readonly sibling: readonly Json[];
}

/** New mail of the parent and of the other task child, sent while the faulted child waits for its store. */
async function othersSave(run: Run, name: string): Promise<OtherMail> {
  const { host } = run;
  const parent = await parentSaves(run, `parent-while-${name}`).catch((error: unknown) => ({
    error: String(error),
  }));
  const sibling: Json[] = [];
  for (const [kind, siblingTopic] of [
    ["direct", `notifications.agent.${run.sibling.child.address}`],
    ["topic", run.sibling.topic],
  ] as const) {
    const other = await post(run, siblingTopic, piTag(`other-child-${name}-${kind}`));
    try {
      await savedOnce({ ...run, ...run.sibling }, other);
      await until("the other task child's model to read its mail while the fault holds", () =>
        run.sibling.script.heard(other.words) > 0 ? true : undefined
      );
      sibling.push({
        kind,
        words: other.words,
        child: run.sibling.child,
        rows: await childRows({ host, child: run.sibling.child }, other.words),
        heard: run.sibling.script.heard(other.words),
        delivery: doneFor(run, other),
      });
    } catch (error) {
      sibling.push({ kind, words: other.words, error: String(error) });
    }
  }
  return { parent, sibling };
}

function assertOthersSaved({ parent, sibling }: OtherMail): void {
  assert(!("error" in parent), `The parent's mail stopped behind its child's save: ${parent.error}`);
  assert.equal(sibling.length, 2);
  for (const other of sibling) {
    assert(!("error" in other), `Another task child's ${other.kind} mail stopped: ${other.error}`);
    assert.equal(other.rows.length, 1);
    assert.equal(other.heard, 1);
  }
}

/**
 * Adds to `faults` each new copy that was answered done before the first one's save, and each notice that started a
 * turn. Neither ends the run, so one run also shows whether the mail then comes once.
 */
async function withoutASave(run: Run, stage: Stage, faults: Set<string>): Promise<Mail[]> {
  const { scenarios, host, dir } = run;
  const isLong = stage.name === "unanswered-for-long";
  const mails: Mail[] = [];
  for (const [index, topic] of stage.topics.entries()) {
    const route = index === 0 ? "direct" : "topic";
    const words = piTag(`subagent-${stage.name}-${index}`);
    const isRefused = stage.name === "refused";
    const refusedWrite = isRefused && host.storage === "sql";
    const expectedRows = refusedWrite ? 0 : 1;
    const eventsFloor = holdEvents(host).length;
    const noticesBefore = await storedNotices(run);
    const fault = await (
      refusedWrite ? refuseSave(run, words) : holdAnswer(run, words, isRefused ? "refused" : "unanswered")
    ).catch((error: unknown) => {
      throw new Refusal(`Pi child save setup not reached: no fault for "${stage.name}": ${error}`);
    });
    let endedAt = 0;
    let othersAgainAt = 0;
    let copy: Mail | undefined;
    try {
      const mail = await post(run, topic, words);
      mails.push(mail);
      let doneSince: number | undefined;
      const reached = await until(
        "this direct or topic message to reach the task child and meet its save fault",
        async () => {
          const exposures = exposuresOf(run, words, eventsFloor);
          const tries = await fault.tries();
          const rows = await childRows(run, words);
          if (!refusedWrite && tries === 0 && doneFor(run, mail) !== undefined) {
            // The hold lets a call pass that comes before the line is listed. The plugin then asks again.
            doneSince ??= Date.now();
            if (Date.now() - doneSince > QUIET_MS)
              throw new Refusal(
                "Pi child save setup not reached: done arrived without an intercepted confirmation"
              );
          }
          return exposures.length > 0 && tries > 0 && (refusedWrite || rows.length > 0)
            ? { exposures, tries, rows }
            : undefined;
        },
        SETTLE_MS
      ).catch((error: unknown) => {
        if (!(error instanceof DeadlineError) && !(error instanceof Refusal)) throw error;
        const exposures = exposuresOf(run, words, eventsFloor);
        assert(exposures.length > 0, `The task child never got its mail: ${words}`);
        throw new Refusal(`Pi child save setup not reached: the exposed message never met the fault: ${error}`);
      });
      // The premature-done verdict requires this message's exposure and an actual fault hit.
      if (refusedWrite && reached.rows.length > 0)
        throw new Refusal("Pi child save setup not reached: the trigger took the line it must refuse");
      assert.equal(reached.rows.length, expectedRows, "The faulted message has the wrong stored row count");
      const writtenAt = Date.now();
      const others = await othersSave(run, `${stage.name}-${index}`);
      // A notice can wait unseen for the child's next turn, so none seen here is no verdict.
      const seenAt = isLong
        ? await until(
            "a notice to the task child that its store gives no answer",
            async () => {
              const [event] = toldSince(run, UNAVAILABLE, eventsFloor);
              if (event !== undefined) return event.at as number;
              const stored = noticesIn(await journalAt(host, run.child.path), UNAVAILABLE);
              const line = stored[noticesBefore.child.length];
              return line === undefined ? undefined : stampOf(line);
            },
            NOTICE_MS
          ).catch((error: unknown) => {
            if (!(error instanceof DeadlineError)) throw error;
            return undefined;
          })
        : undefined;
      othersAgainAt = Date.now();
      const othersAfterTheNotice = isLong
        ? await othersSave(run, `${stage.name}-${index}-after-the-notice`)
        : undefined;
      const quietSince = isLong ? (seenAt ?? othersAgainAt) : writtenAt;
      await Bun.sleep(Math.max(0, stage.quietMs - (Date.now() - quietSince)));
      const again = await copyOf(run, mail);
      copy = again;
      await until("the running program to answer for this message's new copy", () =>
        withAnswers(run, again).some(({ answers }) => answers.length > 0) ? true : undefined
      ).catch((error: unknown) => {
        if (!(error instanceof DeadlineError)) throw error;
        throw new Refusal(
          `Pi child save setup not reached: the new copy never came to the program: ${error}`
        );
      });
      await Bun.sleep(QUIET_MS);
      const exposures = exposuresOf(run, words, eventsFloor);
      const tries = await fault.tries();
      const saved = await childRows(run, words);
      const early = doneFor(run, mail);
      const earlyCopy = doneFor(run, again);
      const faultEvents = holdEvents(host).slice(eventsFloor).filter(
        (event) =>
          event.session === run.child.session &&
          (event.words === words || (Array.isArray(event.words) && event.words.includes(words)))
      );
      const notices = toldSince(run, UNAVAILABLE, eventsFloor);
      const restored = toldSince(run, RESTORED, eventsFloor);
      const newNotices = noticesSince(noticesBefore, await storedNotices(run));
      const exposedAt: number = reached.exposures[0]!.at;
      record(join(dir, "child-save.jsonl"), {
        stage,
        storage: host.storage,
        fault: refusedWrite ? "sql-write-refusal" : isRefused ? "confirmation-refusal" : "confirmation-hold",
        faultEvents,
        route,
        words,
        writtenAt,
        readAt: Date.now(),
        tries,
        childPath: run.child.path,
        childRows: saved.length,
        exposures,
        ...others,
        seenAt,
        othersAgainAt,
        othersAfterTheNotice,
        notices: notices.map(({ at, message }) => ({ at, afterExposureMs: at - exposedAt, message })),
        restored,
        newNotices,
        noticesBefore: {
          unavailable: noticesBefore.child.length,
          restored: noticesBefore.childRestored.length,
        },
        noticesHeard: {
          unavailable: run.script.heard(UNAVAILABLE),
          restored: run.script.heard(RESTORED),
        },
        original: { sequence: mail.sequence, deliveries: withAnswers(run, mail) },
        copy: {
          sequence: again.sequence,
          deliveries: withAnswers(run, again),
          isDoneEarly: earlyCopy !== undefined,
        },
        parentRecordsOfThisMessage: piRecords(await host.journal()).filter(
          ({ payload }) => payload?.identity?.eventId === mail.envelope.event_id
        ),
        heard: run.script.heard(words),
        early: early === undefined ? [] : [{ delivery: early, answers: scenarios.relay.answers(early) }],
      });
      if (tries === 0)
        throw new Refusal("Pi child save setup not reached: the exact message met no save fault");
      if (refusedWrite && saved.length > 0)
        throw new Refusal("Pi child save setup not reached: the trigger did not remain in force");
      if (!isRefused && faultEvents.some(({ step }) => step !== "asked"))
        throw new Refusal("Pi child save setup not reached: the store answered while the driver held its answer");
      assert.equal(
        saved.length,
        expectedRows,
        "The faulted message's stored row count changed after its new copy"
      );
      assert.equal(early, undefined, `${DONE_BEFORE_THE_SAVE} (${stage.name})`);
      if (earlyCopy !== undefined) faults.add(`${COPY_DONE_BEFORE_THE_SAVE} (${stage.name}, ${route})`);
      assertOthersSaved(others);
      assert.equal(exposures.length, 1, "The task child was exposed to the unanswered message twice");
      assert(run.script.heard(words) <= 1, "The task child's model received the unanswered message twice");
      const toldAt = [...notices.map(({ at }) => at as number), ...newNotices.child.map(stampOf)];
      assert(toldAt.every((at) => at - exposedAt > TOLD_AFTER_MS), TOLD_TOO_EARLY);
      assert(notices.length <= 1 && newNotices.child.length <= 1, NOT_TOLD_ONCE);
      assertNobodyElseTold(newNotices);
      if (isLong) {
        assert.equal(
          restored.length + newNotices.childRestored.length,
          0,
          TOLD_OF_ITS_RETURN_TOO_EARLY
        );
        assertOthersSaved(othersAfterTheNotice!);
        const entries = piEntries(await journalAt(host, run.child.path));
        const rowAt = entries.findIndex(({ id }) => id === saved[0]!.uuid);
        const ownAnswer = rowAt < 0 ? undefined : entries.slice(rowAt + 1).find(isCompleted);
        if (ownAnswer === undefined || stampOf(ownAnswer) - exposedAt > TOLD_AFTER_MS)
          throw new Refusal(
            "Pi child save setup not reached: the message's own turn had not ended within a minute"
          );
        for (const turn of noticeTurns(run, noticesBefore, route)) faults.add(turn);
      }
    } finally {
      endedAt = Date.now();
      await fault.end();
    }
    const mail = mails.at(-1)!;
    if (!refusedWrite)
      await until(
        "the child's real confirmation method to answer after the fault ends",
        () => holdEvents(host).slice(eventsFloor).find(
          (event) =>
            event.session === run.child.session &&
            ((event.step === "answered" && event.words === mail.words) ||
              (event.step === "confirmed" && Array.isArray(event.words) && event.words.includes(mail.words)))
        ),
        SETTLE_MS
      );
    await savedOnce(run, mail);
    await copySettled(run, copy!);
    if (isLong) await Bun.sleep(QUIET_MS);
    const delivery = doneFor(run, mail)!;
    const rows = await childRows(run, words);
    const newNotices = noticesSince(noticesBefore, await storedNotices(run));
    record(join(dir, "child-save.jsonl"), {
      stage: stage.name,
      route,
      words,
      endedAt,
      settled: { delivery, answers: scenarios.relay.answers(delivery) },
      copy: { sequence: copy!.sequence, deliveries: withAnswers(run, copy!) },
      notices: toldSince(run, UNAVAILABLE, eventsFloor),
      restored: toldSince(run, RESTORED, eventsFloor),
      newNotices,
      noticesHeard: {
        unavailable: run.script.heard(UNAVAILABLE),
        restored: run.script.heard(RESTORED),
      },
      rows,
    });
    assert.equal(rows.length, 1, "The task child's message came again after its store answered");
    assertNobodyElseTold(newNotices);
    if (isLong) for (const turn of noticeTurns(run, noticesBefore, route)) faults.add(turn);
    // The child's next real turn. Both notices may have waited for it, so only now are they judged.
    const next = await post(
      run,
      `notifications.agent.${run.child.address}`,
      piTag(`subagent-next-turn-${stage.name}-${index}`)
    );
    await savedOnce(run, next);
    await completedChildAnswer(run, next);
    mails.push(next);
    const stored = await storedNotices(run);
    const told = noticesSince(noticesBefore, stored);
    const seen = toldSince(run, UNAVAILABLE, eventsFloor);
    const seenRestored = toldSince(run, RESTORED, eventsFloor);
    const exposedAt: number = exposuresOf(run, words, eventsFloor)[0]!.at;
    record(join(dir, "child-save.jsonl"), {
      stage: "notices-at-the-next-turn",
      of: stage.name,
      route,
      words: next.words,
      exposedAt,
      othersAgainAt,
      endedAt,
      told,
      sentAfterExposureMs: told.child.map((notice) => stampOf(notice) - exposedAt),
      seen,
      seenRestored,
      noticesHeard: {
        unavailable: run.script.heard(UNAVAILABLE),
        restored: run.script.heard(RESTORED),
      },
    });
    // A shorter stage that took more than a minute may have told the child too.
    const isTold = isLong || told.child.length + seen.length > 0;
    assert.equal(told.child.length, isTold ? 1 : 0, NOT_TOLD_ONCE);
    assert.equal(told.childRestored.length, isTold ? 1 : 0, NOT_TOLD_OF_ITS_RETURN);
    assert(seen.length <= 1, NOT_TOLD_ONCE);
    assert(seenRestored.length <= 1, NOT_TOLD_OF_ITS_RETURN);
    assertNobodyElseTold(told);
    assertNoticesRead(run, stored);
    assert(
      told.childRestored.every((line) => stampOf(line) >= endedAt),
      TOLD_OF_ITS_RETURN_TOO_EARLY
    );
    const [notice] = told.child;
    if (notice === undefined) continue;
    assert(stampOf(notice) - exposedAt > TOLD_AFTER_MS, TOLD_TOO_EARLY);
    assert(
      !isLong || stampOf(notice) <= othersAgainAt,
      `The task child was told of its store only after the driver had waited ${NOTICE_MS} ms`
    );
    assert.equal(
      notice.details.subagentIdentity,
      undefined,
      "The notice carries a message's identity"
    );
    assert.match(text(notice.content), /^\s*error: "?[^\s"]/m, "The notice gives no reason");
    const entries = piEntries(await journalAt(host, run.child.path));
    const rowAt = entries.findIndex(({ id }) => id === rows[0]!.uuid);
    const noticeAt = entries.findIndex(({ id }) => id === notice.id);
    assert(
      rowAt >= 0 && rowAt < noticeAt,
      "The notice stands before the line of the message that waits"
    );
  }
  return mails;
}

async function copied(run: Run, mail: Mail): Promise<void> {
  await copySettled(run, await copyOf(run, mail));
}

async function startChildren(
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  topic: string,
  idleTtlMs: number
): Promise<Run> {
  const parentMark = piTag("parent-of-the-subagents");
  const siblingTopic = teamTopic("other-subagent-save");
  const plans = [topic, siblingTopic].map((following, index) => ({
    name: index === 0 ? "SaveChild" : "OtherSaveChild",
    mark: piTag(`task-subagent-${index}`),
    topic: following,
  }));
  const secondScript = new ChildScript(
    scenarios.door.url,
    plans[1]!.mark,
    parentMark,
    [
      { tool: "envoy_whoami", input: {} },
      { tool: "envoy_subscribe", input: { topics: [siblingTopic] } },
    ],
    join(dir, "other-subagent-model.jsonl")
  );
  const scripts = [
    new ChildScript(
      secondScript.url,
      plans[0]!.mark,
      parentMark,
      [
        { tool: "envoy_whoami", input: {} },
        { tool: "envoy_subscribe", input: { topics: [topic] } },
      ],
      join(dir, "subagent-model.jsonl")
    ),
    secondScript,
  ];
  host.extensionsBefore = [join(scenarios.rig.root, HOLD)];
  host.files["agent/config.yml"] = [
    "modelRoles:",
    ...["default", "smol", "slow", "task", "tiny"].map((role) => `  ${role}: ${MODEL}`),
    "tools:",
    "  xdev: false",
    "task:",
    `  agentIdleTtlMs: ${idleTtlMs}`,
    "",
  ].join("\n");
  const launch = host.launch.bind(host);
  host.launch = (resume, plugin) => ({
    ...launch(resume, plugin),
    model: scripts[0]!.url,
  });
  await host.start();
  await scenarios.tool(
    host,
    "task",
    {
      i: "Starting two task subagents",
      context: "Each subagent has its own conversation.",
      tasks: plans.map(({ name, mark }) => ({
        name,
        task: `${mark}\nReport your Envoy address, follow the topic, then end your work.`,
        solutionSpace: "one scripted course",
      })),
    },
    parentMark
  );
  const neverReady = (error: unknown): never => {
    throw new Refusal(
      `Pi child save setup not reached: the task child never became ready: ${error}`
    );
  };
  const children: Child[] = [];
  for (const [index, script] of scripts.entries()) {
    const { name } = plans[index]!;
    await until(
      "the real task child to call its scripted tools",
      () => script.result("envoy_subscribe"),
      120_000,
      () => [...script.asked]
    ).catch(neverReady);
    const { session_id: address, subagent } = JSON.parse(script.result("envoy_whoami") ?? "{}");
    if (typeof address !== "string" || !address.startsWith("subagent~"))
      throw new Refusal(`Pi child save setup not reached: the task child has no Envoy address: ${address}`);
    const session: string = subagent?.session_id;
    if (!session || session === host.id)
      throw new Refusal("Pi child save setup not reached: the task child has no session of its own");
    const { path, answer, job } = await until(
      "the real task child to finish its task",
      () => finishedTask(host, name, session, "envoy_subscribe"),
      120_000
    ).catch(neverReady);
    children.push({ session, address, path });
    record(join(dir, "child-save.jsonl"), {
      stage: "task-finished",
      storage: host.storage,
      name,
      session,
      path,
      answer,
      job,
    });
  }
  assert.notEqual(children[0]!.session, children[1]!.session, "The task tool did not make two children");
  const run: Run = {
    scenarios,
    host,
    script: scripts[0]!,
    child: children[0]!,
    sibling: { child: children[1]!, script: scripts[1]!, topic: siblingTopic },
    dir,
  };
  await requireHold(run);
  return run;
}

/** Two real task children. Oh My Pi parks one that is idle for `idleTtlMs`, and never parks one for 0. */
export const childrenOf = (
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  topic: string,
  idleTtlMs = 0
): Promise<Run> =>
  startChildren(scenarios, host, dir, topic, idleTtlMs).catch((error: unknown) => {
    throw new Refusal(`Pi child save setup not reached: ${error}`);
  });

/** Saves the program's log, the hold's rows and both children's real journals with the evidence. */
export async function capture({ host, child, sibling, dir }: Run): Promise<void> {
  writeFileSync(join(dir, "program.log"), host.programLog(), { mode: 0o600 });
  writeFileSync(
    join(dir, "child-save-hold.jsonl"),
    present(join(host.root, "proof", "child-save-hold.jsonl")),
    { mode: 0o600 }
  );
  for (const [name, { path }] of [
    ["subagent-journal.jsonl", child],
    ["other-subagent-journal.jsonl", sibling.child],
  ] as const)
    await journalAt(host, path).then(
      (raw) => writeFileSync(join(dir, name), raw, { mode: 0o600 }),
      (error: unknown) => record(join(dir, "capture-failures.jsonl"), { error: String(error) })
    );
}

async function openChild(
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  topic: string
): Promise<{ readonly run: Run; readonly before: readonly Mail[] }> {
  const run = await childrenOf(scenarios, host, dir, topic);
  const before: Mail[] = [];
  for (const [child, script, following] of [
    [run.child, run.script, topic],
    [run.sibling.child, run.sibling.script, run.sibling.topic],
  ] as const) {
    for (const to of [`notifications.agent.${child.address}`, following]) {
      const mail = await post(run, to, piTag(`subagent-${child.session}-can-save`));
      // Candidate savedOnce faults are deliberately outside the true setup catch.
      await savedOnce({ ...run, child, script }, mail);
      if (child === run.child) before.push(mail);
    }
  }
  scenarios.note(host, "subagent", {
    parent: {
      session: host.id,
      path: host.storage === "file" ? host.journalFile() : await host.sqlTranscriptPath(),
      storage: host.storage,
    },
    child: run.child,
    sibling: { child: run.sibling.child, topic: run.sibling.topic },
    topic,
    registered: await scenarios.topics(host.id),
    taskChildren: 2,
  });
  return { run, before };
}

export async function piChildSave(scenarios: PiScenarios, dir: string): Promise<void> {
  if (scenarios.selection.placement !== "local")
    throw new Refusal("lost-record/pi-child-save uses the real local Pi program with file or exclusive SQL storage");
  const host = scenarios.pi(dir, {
    storage: selectedStorage(),
    tools: ["task"],
    environment: { OMP_SESSION_EXCLUSIVE: "1" },
  });
  const topic = teamTopic("subagent-save");
  const { run, before } = await openChild(scenarios, host, dir, topic);
  const faults = new Set<string>();
  try {
    const noticesAtStart = await storedNotices(run);
    const direct = `notifications.agent.${run.child.address}`;
    const stages: readonly Stage[] = [
      { name: "refused", topics: [direct, topic], quietMs: 3 * QUIET_MS },
      { name: "unanswered", topics: [direct, topic], quietMs: QUIET_MS },
      { name: "unanswered-for-long", topics: [direct, topic], quietMs: LONG_MS },
    ];
    const mails = [...before];
    for (const stage of stages) {
      mails.push(...(await withoutASave(run, stage, faults)));
    }
    const noticesOfTheStages = await storedNotices(run);
    for (const mail of mails) await completedChildAnswer(run, mail);
    for (const mail of mails) await copied(run, mail);
    const fresh = await post(run, direct, piTag("subagent-new-mail-after-its-store-answers"));
    await savedOnce(run, fresh);
    await completedChildAnswer(run, fresh);
    for (const { words } of [...mails, fresh]) {
      assert.equal(
        (await childRows(run, words)).length,
        1,
        `The subagent's journal does not hold this message exactly once: ${words}`
      );
      assert.equal(run.script.heard(words), 1, `The subagent did not get this once: ${words}`);
      assert.equal(
        (await scenarios.rows(host, words)).length,
        0,
        `The parent's conversation shows its subagent's mail: ${words}`
      );
    }
    // The new message above got an answer, so the child's model has read every notice that stands before it.
    const told = await storedNotices(run);
    assertNoticesRead(run, told);
    const later = noticesSince(noticesOfTheStages, told);
    assert.deepEqual(
      [...later.child, ...later.childRestored],
      [],
      "The task child was told of its store again after the last stage"
    );
    assertNobodyElseTold(noticesSince(noticesAtStart, told));
  } catch (error) {
    if (faults.size === 0) throw error;
    throw new AggregateError([error], `${[...faults].join("; ")} && ${error}`);
  } finally {
    await capture(run);
  }
  assert.equal(faults.size, 0, `The mail came once, but: ${[...faults].join("; ")}`);
}

/**
 * The child's line is saved, its model gives no answer, and the idle child parks with that save not confirmed.
 * Envoy's next copy of the same message then wakes the child in the same program. No program stops or starts here.
 */
export async function piChildRepeat(scenarios: PiScenarios, dir: string): Promise<void> {
  if (scenarios.selection.placement !== "local")
    throw new Refusal("lost-record/pi-child-repeat uses the real local Pi program with file or exclusive SQL storage");
  const { relay } = scenarios;
  const host = scenarios.pi(dir, {
    storage: selectedStorage(),
    tools: ["task"],
    environment: { OMP_SESSION_EXCLUSIVE: "1" },
  });
  const run = await childrenOf(scenarios, host, dir, teamTopic("subagent-repeat"), PARK_MS);
  const { child, script, sibling } = run;
  try {
    const direct = `notifications.agent.${child.address}`;
    const before = await post(run, direct, piTag("subagent-can-save-before-its-repeat"));
    await savedOnce(run, before);
    await completedChildAnswer(run, before);
    const { pid } = await host.state();
    const words = piTag("subagent-line-without-an-answer");
    const floor = holdEvents(host).length;
    script.failing.add(words);
    // The confirmation is refused, not the write, for both stores: the line must stand in the journal.
    const fault = await holdAnswer(run, words, "refused").catch((error: unknown) => {
      throw new Refusal(`Pi child repeat setup not reached: no refused confirmation: ${error}`);
    });
    const mail = await post(run, direct, words).catch(async (error: unknown) => {
      await fault.end();
      throw error;
    });
    const requireNoDone = async (): Promise<void> => {
      if (doneFor(run, mail) === undefined) return;
      if ((await fault.tries()) === 0)
        throw new Refusal("Pi child repeat setup not reached: done arrived without an intercepted confirmation");
      assert.fail(`${DONE_BEFORE_THE_SAVE} (repeat)`);
    };
    const orNothing = (error: unknown): undefined => {
      if (!(error instanceof DeadlineError)) throw error;
      return undefined;
    };
    let closed: Json | undefined;
    let premise: Awaited<ReturnType<typeof storedTurn>>;
    let second: Json | undefined;
    let tries = 0;
    try {
      const first = await until(
        "the message to reach the task child",
        async () => {
          await requireNoDone();
          return exposuresOf(run, words, floor)[0];
        },
        SETTLE_MS
      ).catch(orNothing);
      assert(first !== undefined, `The task child never got its mail: ${words}`);
      const exposedAt: number = first.at;
      closed = await until(
        "the idle task child to park",
        async () => {
          await requireNoDone();
          return holdEvents(host)
            .slice(floor)
            .find(
              (event) =>
                event.step === "closed" &&
                event.pid === pid &&
                event.session === child.session &&
                event.at >= exposedAt
            );
        },
        SETTLE_MS
      ).catch(orNothing);
      if (closed === undefined)
        throw new Refusal("Pi child repeat setup not reached: the idle task child was never parked");
      tries = await fault.tries();
      if (tries === 0)
        throw new Refusal("Pi child repeat setup not reached: the exact message met no refused confirmation");
      premise = await until("the failed turn after the stored line", async () => {
        const turn = await storedTurn(run, words);
        return turn !== undefined && turn.answers.length > 0 ? turn : undefined;
      }).catch(orNothing);
      if (premise === undefined || !premise.answers.every(({ message }) => message.stopReason === "error"))
        throw new Refusal(
          "Pi child repeat setup not reached: the journal does not hold the line with only a failed turn after it"
        );
      if (premise.row.entry.details?.subagentIdentity?.eventId !== mail.envelope.event_id)
        throw new Refusal("Pi child repeat setup not reached: the stored line does not name its message");
      // From here the message is unsettled, its line is saved and no answer follows it.
      second = await until("the next copy to reach the task child", async () => {
        await requireNoDone();
        return exposuresOf(run, words, floor)[1];
      }).catch(orNothing);
    } finally {
      // A child that stayed idle here would park again and earn a third copy, so its store answers at once.
      await fault.end();
    }
    const settled =
      second === undefined
        ? undefined
        : await until("Envoy to be answered done for the second copy", () => doneFor(run, mail), SETTLE_MS).catch(
            orNothing
          );
    const rows = await childRows(run, words);
    const parentRows = await scenarios.rows(host, words);
    const siblingRows = await childRows({ host, child: sibling.child }, words);
    const { pid: lastPid } = await host.state();
    // The hold's rows of this child stand in the order in which the program wrote them.
    const course = holdEvents(host)
      .slice(floor)
      .filter(
        ({ step, session, message }) =>
          session === child.session &&
          (step === "closed" ||
            step === "installed" ||
            (step === "message-end" && JSON.stringify(message?.content).includes(words)))
      )
      .map(({ at, pid, step }) => ({ at, pid, step }));
    const nextOf = (step: string, from: number): number =>
      course.findIndex((event, index) => index > from && event.step === step);
    const firstAt = nextOf("message-end", -1);
    const secondAt = nextOf("message-end", firstAt);
    const closedAt = nextOf("closed", firstAt);
    const reopenedAt = nextOf("installed", closedAt);
    record(join(dir, "child-save.jsonl"), {
      stage: "repeat-of-a-line-without-an-answer",
      storage: host.storage,
      child,
      words,
      eventId: mail.envelope.event_id,
      pid,
      lastPid,
      tries,
      closed,
      course,
      reopened: course[reopenedAt],
      premise,
      exposures: exposuresOf(run, words, floor),
      saysItMayBeARepeat: rows.map((row) => saysItMayBeARepeat(rowText(row))),
      rows,
      parentRows,
      siblingRows,
      settled,
      copies: relay.deliveries
        .slice(mail.floor)
        .filter((row) => row.session === host.id && row.data.includes(words))
        .map((delivery) => ({ delivery, answers: relay.answers(delivery) })),
    });
    if (lastPid !== pid)
      throw new Refusal("Pi child repeat setup not reached: another program ran before the second copy");
    assert(second !== undefined, NO_SECOND_COPY);
    assert(secondAt > closedAt, SHOWN_BEFORE_ITS_CLOSE);
    if (reopenedAt < 0 || reopenedAt > secondAt)
      throw new Refusal(
        "Pi child repeat setup not reached: no new start of the closed child was observed before its second copy"
      );
    assert.deepEqual(
      rows.map((row) => saysItMayBeARepeat(rowText(row))),
      [false, true],
      NO_REPEAT_LINE
    );
    assert.deepEqual(
      rows.map(({ entry }) => entry.details?.subagentIdentity?.eventId),
      [mail.envelope.event_id, mail.envelope.event_id],
      "The two copies in the task child's journal do not name the same message"
    );
    assert(settled !== undefined, `The second copy was not answered done after its store answered: ${words}`);
    assert.equal(parentRows.length, 0, `The parent's conversation shows its subagent's mail: ${words}`);
    assert.equal(siblingRows.length, 0, `Another task child got this mail: ${words}`);
    await until("the task child's model to read that the message may be a repeat", () =>
      script.heardAsARepeat(words) ? true : undefined
    );
    await completedChildAnswer(run, mail, 1);
    await copied(run, mail);
    assert.equal((await childRows(run, words)).length, 2, `A message with an answer came again: ${words}`);
    assert.equal(script.heard(words), 2, `The task child's model did not get exactly two copies: ${words}`);
  } finally {
    await capture(run);
  }
}

/**
 * The program is killed after the notice of an ended subagent's first message is saved, and before that message's
 * record is. After the start, a second message for the same subagent joins the first one's group.
 */
export async function piEndedChild(scenarios: PiScenarios, dir: string): Promise<void> {
  if (scenarios.selection.placement !== "local")
    throw new Refusal("lost-record/pi-ended-child uses the real local Pi program with file or exclusive SQL storage");
  const { relay } = scenarios;
  const host = scenarios.pi(dir, {
    storage: selectedStorage(),
    tools: ["task"],
    environment: { OMP_SESSION_EXCLUSIVE: "1" },
  });
  if (!readFileSync(scenarios.rig.plugin, "utf8").includes("child-save-groups.jsonl"))
    throw new Refusal(
      "Pi ended child setup not reached: compose the source-bound pi-child-save-wire.py proof observer on the held product before bundling"
    );
  const recordsOf = async ({ envelope }: Mail): Promise<Json[]> =>
    (await scenarios.records(host, "completion")).filter(
      ({ payload }) => payload.identity?.eventId === envelope.event_id
    );
  const { run } = await openChild(scenarios, host, dir, teamTopic("ended-subagent"));
  try {
    await host.kill();
    const childJournals = await Promise.all(
      [run.child, run.sibling.child].map(async (child) => ({
        child,
        raw: await journalAt(host, child.path),
      }))
    );
    await host.start(true);
    const firstCut = async (): Promise<{ readonly mail: Mail; readonly pid: number }> => {
      if (host.storage === "file") {
        for (let attempt = 1; attempt <= FILE_CUT_TRIES; attempt += 1) {
          const { pid } = await host.state();
          const liveness = noReopenedChildren(run, pid);
          const words = piTag(`ended-subagent-first-${attempt}`);
          const stopped = await watchForPiRow({
            host,
            words,
            pid,
            evidence: join(dir, `ended-child-row-watch-${attempt}`),
          }).catch((error: unknown) => {
            throw new Refusal(`Pi ended child setup not reached: no file-row watcher: ${error}`);
          });
          const mail = await post(run, `notifications.agent.${run.child.address}`, words);
          let watchError: unknown;
          try {
            await stopped();
            await Bun.sleep(1_000);
          } catch (error) {
            watchError = error;
          } finally {
            await host.kill();
          }
          const rows = await scenarios.rows(host, mail.words);
          const completion = await recordsOf(mail);
          const done = doneFor(run, mail);
          const qualified = watchError === undefined && rows.length === 1 && completion.length === 0 && done === undefined;
          record(join(dir, "child-save.jsonl"), {
            stage: "ended-before-kill",
            storage: host.storage,
            attempt,
            pid,
            liveness,
            words,
            qualified,
            rows,
            completion,
            done,
            watchError: watchError === undefined ? undefined : String(watchError),
          });
          await host.saveJournal(join(dir, `parent-journal-at-file-cut-${attempt}.jsonl`));
          assert(rows.length <= 1, SHOWN_AGAIN);
          assert(
            completion.length > 0 || done === undefined,
            "The first message was answered done before its record was saved"
          );
          if (completion.length > 0) parentNotice(rows, words);
          if (qualified) return { mail, pid };
          if (watchError !== undefined) {
            throw new Refusal(`Pi ended child setup not reached: the file-row cut was not observed: ${watchError}`);
          }
          await host.start(true);
          const restarted = await host.state();
          noReopenedChildren(run, restarted.pid);
          await until(
            "the ended child's mail from a missed file cut to finish after restart",
            () => doneFor(run, mail),
            SETTLE_MS
          );
          parentNotice(await scenarios.rows(host, words), words);
          endedCompletion(await recordsOf(mail));
        }
        throw new Refusal(
          `Pi ended child setup not reached: none of ${FILE_CUT_TRIES} file cuts stopped after A's saved parent notice and before its completion`
        );
      }
      const { pid } = await host.state();
      const liveness = noReopenedChildren(run, pid);
      const id = randomUUID();
      const hold = await host.holdSave([id, '"kind":"completion"']).catch((error: unknown) => {
        throw new Refusal(`Pi ended child setup not reached: no completion-write hold: ${error}`);
      });
      const mail = await whileHeld(hold, async () => {
        const mail = await post(
          run,
          `notifications.agent.${run.child.address}`,
          piTag("ended-subagent-first"),
          { event_id: id }
        );
        await until(
          "PostgreSQL to hold A's record, or a premature completion answer",
          async () => ((await hold.isHeld()) || doneFor(run, mail) !== undefined ? true : undefined),
          SETTLE_MS
        ).catch((error: unknown) => {
          if (!(error instanceof DeadlineError)) throw error;
        });
        const held = await hold.isHeld();
        const rows = await scenarios.rows(host, mail.words);
        const completion = await recordsOf(mail);
        record(join(dir, "child-save.jsonl"), {
          stage: "ended-before-kill",
          storage: host.storage,
          pid,
          liveness,
          held,
          rows,
          completion,
          done: doneFor(run, mail),
        });
        if (!held && completion.length > 0)
          throw new Refusal("Pi ended child setup not reached: the completion hold missed its write");
        parentNotice(rows, mail.words);
        assert.equal(doneFor(run, mail), undefined, "The first message was answered done before its record was saved");
        if (!held)
          throw new Refusal("Pi ended child setup not reached: no intercepted completion write");
        await host.kill();
        return mail;
      });
      return { mail, pid };
    };
    const { mail: first, pid: previousPid } = await firstCut();
    parentNotice(await scenarios.rows(host, first.words), first.words);
    assert.equal((await recordsOf(first)).length, 0, "The first message's record was saved");
    assert.equal(doneFor(run, first), undefined, "The first message was answered done");
    await host.saveJournal(join(dir, "parent-journal-at-the-kill.jsonl"));
    await host.start(true);
    const { pid } = await host.state();
    assert.notEqual(pid, previousPid, "The ended-child restart reused the old program");
    const liveness = noReopenedChildren(run, pid);
    // Set the floor after start, then inject the original stream frame. A global relay observation before
    // a subscriber existed can no longer qualify A. Only this frame's actual host reply can qualify it.
    const again: Mail = { ...first, floor: relay.deliveries.length };
    const original = await relay.delivery(host.id, first.words, first.floor);
    const replayed = await relay.redeliver(original);
    const firstReceipt = await until("the restarted program to answer received for A", () =>
      relay.answers(replayed).find(({ data }) => data === "received")
    );
    const second = await post(run, first.topic, piTag("ended-subagent-second"));
    const secondFrame = await relay.delivery(host.id, second.words, second.floor);
    const secondReceipt = await until("the restarted program to answer received for B", () =>
      relay.answers(secondFrame).find(({ data }) => data === "received")
    );
    // A correct candidate can remove saved A before #tell. The observer must see B's actual group;
    // A's presence in that group is recorded only to qualify the whole-group-identity control.
    await until(
      "the restarted program to finish A and B after its notice",
      () =>
        doneFor(run, again) !== undefined && doneFor(run, second) !== undefined
          ? true
          : undefined,
      SETTLE_MS
    );
    await Bun.sleep(3 * QUIET_MS);
    const firstRows = await scenarios.rows(host, first.words);
    const secondRows = await scenarios.rows(host, second.words);
    const notices = holdEvents(host).filter(
      (event) =>
        event.pid === pid &&
        event.session === host.id &&
        event.step === "message-end" &&
        JSON.stringify(event.message?.content).includes(second.words)
    );
    const noticeAt = notices[0]?.at;
    const records = [await recordsOf(first), await recordsOf(second)];
    const group = jsonl(present(join(host.root, "proof", "child-save-groups.jsonl"))).find(
      (event) =>
        event.step === "tell-group" &&
        event.pid === pid &&
        event.at >= host.launchedAt &&
        event.topic === first.topic &&
        event.messages?.some(({ identity }: Json) => identity?.eventId === second.envelope.event_id)
    );
    const groupContainsFirst =
      group?.messages?.some(({ identity }: Json) => identity?.eventId === first.envelope.event_id) === true;
    const jointNotice = notices.some((event) => JSON.stringify(event.message.content).includes(first.words));
    const qualified =
      group !== undefined &&
      group.at <= noticeAt &&
      firstReceipt.at <= noticeAt &&
      secondReceipt.at <= group.at;
    scenarios.note(host, "ended-subagent", {
      child: run.child,
      storage: host.storage,
      liveness,
      program: { pid, previousPid, launchedAt: host.launchedAt },
      first,
      second,
      replayed,
      secondFrame,
      firstReceipt,
      secondReceipt,
      notices,
      noticeAt,
      group,
      groupContainsFirst,
      jointNotice,
      qualified,
      firstRows,
      secondRows,
      records,
    });
    // Suppressing all of B is a product failure, not a missing-group or missing-ordering refusal.
    assert.equal(secondRows.length, 1, "The second message did not get one notice of its own");
    assert.equal(firstRows.length, 1, SHOWN_AGAIN);
    assert(!jointNotice, SHOWN_AGAIN);
    parentNotice(firstRows, first.words);
    parentNotice(secondRows, second.words);
    for (const rows of records) endedCompletion(rows);
    if (!qualified)
      throw new Refusal(
        "Pi ended child setup not reached: no real restarted-program B tell group was observed before B's host notice"
      );
    for (const mail of [first, second]) {
      await copied(run, mail);
      assert.equal((await scenarios.rows(host, mail.words)).length, 1, SHOWN_AGAIN);
      parentNotice(await scenarios.rows(host, mail.words), mail.words);
      endedCompletion(await recordsOf(mail));
    }
    noReopenedChildren(run, pid);
    for (const { child, raw } of childJournals)
      assert.equal(
        await journalAt(host, child.path),
        raw,
        "An ended task child's journal changed while its parent took its mail"
      );
  } finally {
    writeFileSync(join(dir, "program.log"), host.programLog(), { mode: 0o600 });
    writeFileSync(
      join(dir, "child-save-hold.jsonl"),
      present(join(host.root, "proof", "child-save-hold.jsonl")),
      { mode: 0o600 }
    );
    writeFileSync(
      join(dir, "child-save-groups.jsonl"),
      present(join(host.root, "proof", "child-save-groups.jsonl")),
      { mode: 0o600 }
    );
  }
}
