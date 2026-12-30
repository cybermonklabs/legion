import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { childRows, copyOf, deliveriesOf, doneFor, journalAt, type Mail, post } from "./host-records-pi-child-save";
import { forEvidence, orNothing, selectedStorage, thenEnds, thenEvidence } from "./host-records-pi-follow-saves";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, present, record, Refusal, text } from "./host-records-runtime";

const HOLD = "scripts/e2e/lib/host-records-pi-thread-hold.ts";
const MODEL = "anthropic/claude-haiku-4-5";
/** Oh My Pi's own rule: with nine subagents at work, one of them is on a worker thread. */
const SUBAGENTS = 9;
/** Oh My Pi parks a subagent that is idle for this long. */
const PARK_MS = 1_000;
/** Longer than a row lasts, so that only the main agent ends the subagent. */
const NEVER_PARKS_MS = 900_000;
/** Longer than the 5 s that the plugin of the main agent waits for a worker thread's answer. */
const LATE_MS = 8_000;
/** How long the save goes on being held after the subagent is ended. */
const HELD_MS = 2_000;
/** Longer than the listener's first repeat of a refused copy and the time in which the plugin gathers mail for the main agent. */
const HELD_AFTER_COPY_MS = 4_000;
/** The plugin keeps a copy waiting that comes later than this in a held save. */
const SILENCE_MS = 5_000;
/** The plugin gives up a save that is held for longer, and asks for it again, which is not held. */
const SAVE_LIMIT_MS = 10_000;
/** Longer than the plugin's longest timer and the listener's longest wait, which are both 30 s. */
const QUIET_MS = 40_000;
const STEP_MS = 60_000;
const DONE_MS = 120_000;

const parts = (message: Json): Json[] => (Array.isArray(message.content) ? message.content : []);
const copiesIn = (messages: readonly Json[], words: string): number =>
  messages
    .filter(({ role }) => role === "user")
    .flatMap(({ content }) =>
      typeof content === "string" ? [content] : (content as Json[]).map((part) => text([part]))
    )
    .filter((each) => each.includes(words)).length;

/** A gate that a request reaches, and that the run opens. */
class Gate {
  readonly reached = Promise.withResolvers<void>();
  readonly open = Promise.withResolvers<void>();
  isReached = false;
  async pass(): Promise<void> {
    this.isReached = true;
    this.reached.resolve();
    await this.open.promise;
  }
}

interface Thread {
  readonly index: number;
  readonly name: string;
  readonly address: string;
  readonly session: string;
}

/** The scripted model of the nine subagents. Each says its address; then it stays at work until the run lets it end. */
class ThreadModel {
  readonly url: string;
  readonly threads = new Map<number, Thread>();
  readonly tasks = Array.from({ length: SUBAGENTS }, () => new Gate());
  /** Words whose first copy gets no answer. */
  readonly refusedOnce = new Set<string>();
  /** Words whose answer waits for its gate. */
  readonly slow = new Map<string, Gate>();
  private readonly started = new Set<number>();
  private readonly allStarted = Promise.withResolvers<void>();
  constructor(
    readonly door: string,
    readonly parentMark: string,
    readonly plans: readonly { readonly name: string; readonly mark: string }[],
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
    const sent = pathname.endsWith("/messages") ? await this.scripted(body) : body;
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
  private async scripted(body: string): Promise<string | undefined> {
    const input = JSON.parse(body) as Json;
    const messages: Json[] = input.messages ?? [];
    const said = JSON.stringify(messages);
    const index = this.plans.findIndex(({ mark }) => said.includes(mark));
    if (index < 0 || said.includes(this.parentMark)) return body;
    const called = messages.flatMap(parts).find(({ type, name }) => type === "tool_use" && name === "envoy_whoami");
    const slow = [...this.slow].filter(([words]) => copiesIn(messages, words) > 0);
    const isRefused = [...this.refusedOnce].some((words) => copiesIn(messages, words) === 1);
    record(this.evidence, {
      at: Date.now(),
      index,
      hasCalled: called !== undefined,
      isRefused,
      slow: slow.map(([words]) => ({ words, copies: copiesIn(messages, words) })),
    });
    if (called === undefined) {
      this.started.add(index);
      if (this.started.size === SUBAGENTS) this.allStarted.resolve();
      await this.allStarted.promise;
      return JSON.stringify({
        ...input,
        messages: [{ role: "user", content: "HOST-RECORDS-TOOL:envoy_whoami:{}" }],
      });
    }
    if (!this.threads.has(index)) {
      const result = messages
        .flatMap(parts)
        .find(({ type, tool_use_id }) => type === "tool_result" && tool_use_id === called.id);
      const { session_id: address, subagent } = JSON.parse(text(result?.content)) as Json;
      this.threads.set(index, { index, name: this.plans[index]!.name, address, session: subagent?.session_id });
    }
    await this.tasks[index]!.pass();
    if (isRefused) return undefined;
    for (const [, gate] of slow) await gate.pass();
    return body;
  }
}

interface Run {
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly dir: string;
  readonly script: ThreadModel;
  readonly thread: Thread;
  readonly child: { readonly session: string; readonly address: string; readonly path: string };
  readonly pid: number;
}

const eventsOf = (host: PiHost): Json[] => jsonl(present(join(host.root, "proof", "thread-hold.jsonl")));

/** What the subagent's conversation did since `floor`, in the running program. */
const courseOf = ({ host, child }: Run, step: string, floor = 0): Json[] =>
  eventsOf(host)
    .slice(floor)
    .filter((event) => event.step === step && event.session === child.session);

const shownTo = (run: Run, words: string): Json[] =>
  courseOf(run, "message").filter(({ message }) => JSON.stringify(message.content).includes(words));

async function setUp(scenarios: PiScenarios, dir: string, row: string, parkMs: number): Promise<Run> {
  if (selectedStorage(row) !== "file")
    throw new Refusal("Oh My Pi keeps the subagents of a session in a database on the main thread");
  const host = scenarios.pi(dir, {
    storage: "file",
    tools: ["task", "write"],
    environment: {
      OMP_SESSION_EXCLUSIVE: "1",
      PI_STREAM_FIRST_EVENT_TIMEOUT_MS: "900000",
      PI_STREAM_IDLE_TIMEOUT_MS: "900000",
    },
  });
  const parentMark = piTag("parent-of-nine");
  const plans = Array.from({ length: SUBAGENTS }, (_, index) => ({
    name: `Thread${index + 1}`,
    mark: piTag(`thread-${index + 1}`),
  }));
  const script = new ThreadModel(scenarios.door.url, parentMark, plans, join(dir, "threads-model.jsonl"));
  host.extensionsBefore = [join(scenarios.rig.root, HOLD)];
  host.files["agent/config.yml"] = [
    "modelRoles:",
    ...["default", "smol", "slow", "task", "tiny"].map((role) => `  ${role}: ${MODEL}`),
    "tools:",
    "  xdev: false",
    "task:",
    "  workerThreads: 1",
    "  maxConcurrency: 16",
    `  agentIdleTtlMs: ${parkMs}`,
    "",
  ].join("\n");
  const launch = host.launch.bind(host);
  host.launch = (resume, plugin) => ({ ...launch(resume, plugin), model: script.url });
  await host.start();
  await scenarios.tool(
    host,
    "task",
    {
      i: "Starting nine task subagents",
      context: "Each subagent has its own conversation.",
      tasks: plans.map(({ name, mark }) => ({
        name,
        task: `${mark}\nReport your Envoy address, then end your work.`,
        solutionSpace: "one scripted course",
      })),
    },
    parentMark
  );
  await reached(
    "each of the nine subagents to say its address",
    () => (script.threads.size === SUBAGENTS ? true : undefined),
    3 * STEP_MS
  );
  const { pid } = await host.state();
  const opened = eventsOf(host).filter((event) => event.step === "opened" && event.pid === pid);
  const [onThread, ...others] = opened.filter(({ isMain }) => !isMain);
  premise(
    onThread !== undefined && others.length === 0,
    `Not exactly one of the nine subagents runs on a worker thread: ${JSON.stringify(opened.map(({ session, isMain }) => ({ session, isMain })))}`
  );
  const thread = [...script.threads.values()].find(({ session }) => session === onThread.session);
  premise(
    thread !== undefined && thread.address.startsWith("subagent~") && typeof onThread.path === "string",
    `The subagent on the worker thread has no address of its own: ${JSON.stringify(thread)}`
  );
  const child = { session: thread.session, address: thread.address, path: onThread.path as string };
  // The other eight stay at work, so that Oh My Pi puts this one on a worker thread again when it comes back.
  script.tasks[thread.index]!.open.resolve();
  await reached(
    "the subagent on the worker thread to end its task",
    async () =>
      piEntries(await journalAt(host, child.path)).some(
        ({ message }) => message?.role === "assistant" && message.stopReason === "stop"
      )
        ? true
        : undefined,
    STEP_MS
  );
  record(join(dir, "threads.jsonl"), { at: Date.now(), thread, child, opened });
  return { scenarios, host, dir, script, thread, child, pid };
}

const isDone = (run: Run, mail: Mail): Promise<boolean> =>
  asSetup((async () => doneFor(run, mail) !== undefined)());

/** A program that is gone answers nothing, which is no verdict on the plugin. */
async function stillRuns({ host, pid }: Run): Promise<void> {
  const now = await asSetup(host.state());
  premise(now.pid === pid, "The program that held the subagent no longer runs");
}

/** A message whose answer waits. Answers once the request for the wanted copy waits at the model. */
async function sendSlow(
  run: Run,
  mails: Mail[],
  name: string,
  isRefusedOnce = false
): Promise<{ mail: Mail; gate: Gate }> {
  const { script, child } = run;
  const words = piTag(name);
  const gate = new Gate();
  script.slow.set(words, gate);
  if (isRefusedOnce) script.refusedOnce.add(words);
  const mail = await asSetup(post(run, `notifications.agent.${child.address}`, words));
  mails.push(mail);
  if (isRefusedOnce) {
    const [first] = await reached(
      "the first copy to reach the subagent",
      () => (shownTo(run, words).length > 0 ? shownTo(run, words) : undefined),
      STEP_MS
    );
    await reached(
      "the subagent to stop without an answer to the first copy",
      () => courseOf(run, "closed").find(({ at }) => at >= first!.at),
      STEP_MS
    );
  }
  const isAsked = await orNothing(
    "the subagent's model to be asked about the message",
    () => (gate.isReached ? true : undefined),
    DONE_MS
  );
  await stillRuns(run);
  assert(
    isAsked,
    isRefusedOnce
      ? "The subagent did not get the message again after it had stopped once without an answer"
      : "The subagent did not get the message"
  );
  const shown = shownTo(run, words);
  premise(
    shown.length > 0 && shown.every(({ isMain }) => !isMain),
    `The message did not come to the subagent on its worker thread: ${JSON.stringify(shown)}`
  );
  await Bun.sleep(LATE_MS);
  assert.equal(
    await isDone(run, mail),
    false,
    "Envoy was answered done before the subagent's model had answered the message"
  );
  return { mail, gate };
}

/**
 * Runs `work` while the main session's save of the subagent's answer is held.
 * The save begins once `answer` is called, and `work` gets the moment from which it is held.
 */
async function whileSaving(
  run: Run,
  mail: Mail,
  answer: () => void,
  work: (heldAt: number) => Promise<void>
): Promise<void> {
  const { host, dir } = run;
  const file = join(host.root, "proof", "thread-hold");
  const id = randomUUID();
  await asSetup(
    (async () => {
      writeFileSync(
        `${file}.next`,
        JSON.stringify({ id, session: host.id, parts: [mail.envelope.event_id, '"kind":"completion"'] }),
        { mode: 0o600 }
      );
      renameSync(`${file}.next`, file);
    })()
  );
  await thenEnds(
    dir,
    async () => {
      answer();
      const held = await reached(
        "the main session's save of the subagent's answer",
        async () => {
          const now = eventsOf(host).find((event) => event.step === "held" && event.id === id);
          if (now === undefined)
            premise(!(await isDone(run, mail)), "Envoy was answered done, and no save of the main session was held");
          return now;
        },
        STEP_MS
      );
      await work(held.at as number);
      const heldMs = Date.now() - (held.at as number);
      premise(
        heldMs < SAVE_LIMIT_MS,
        `The save was held for ${heldMs} ms, and the plugin asks for it again after ${SAVE_LIMIT_MS} ms`
      );
    },
    async () => rmSync(file, { force: true })
  );
}

async function staysAtTheSubagent({ scenarios, host, child }: Run, words: string, when: string): Promise<void> {
  const main = await asSetup(scenarios.rows(host, words));
  const others = eventsOf(host).filter(
    ({ step, session, message }) =>
      step === "message" && session !== child.session && JSON.stringify(message.content).includes(words)
  );
  assert.equal(
    main.length + others.length,
    0,
    `${when} the main agent was told of a message that its subagent had answered`
  );
}

/** Envoy hears done for the copy, and no other conversation of the program gets the message meanwhile. */
async function endsAtTheSubagent(run: Run, mail: Mail, when: string): Promise<void> {
  const done = await orNothing(
    "Envoy to be answered done for the message",
    async () => {
      await staysAtTheSubagent(run, mail.words, when);
      return (await isDone(run, mail)) ? true : undefined;
    },
    DONE_MS
  );
  await stillRuns(run);
  assert(done, `${when} Envoy got no done answer for a message that the subagent had answered`);
}

/** No other conversation gets the message later either, and the subagent has it `copies` times. */
async function keepsItThere(run: Run, mail: Mail, copies: number, when: string): Promise<void> {
  for (const until = Date.now() + QUIET_MS; Date.now() < until; await Bun.sleep(1_000))
    await staysAtTheSubagent(run, mail.words, when);
  await stillRuns(run);
  assert.equal(
    (await asSetup(childRows(run, mail.words))).length,
    copies,
    `${when} the subagent does not have the message as often as it was given`
  );
}

async function keep(run: Run, mails: readonly Mail[]): Promise<void> {
  const { scenarios, host, child, dir } = run;
  const { relay } = scenarios;
  writeFileSync(join(dir, "program.log"), host.programLog(), { mode: 0o600 });
  writeFileSync(join(dir, "thread-hold.jsonl"), present(join(host.root, "proof", "thread-hold.jsonl")), { mode: 0o600 });
  writeFileSync(join(dir, "subagent-journal.jsonl"), await journalAt(host, child.path), { mode: 0o600 });
  writeFileSync(join(dir, "main-journal.jsonl"), await host.journal(), { mode: 0o600 });
  for (const mail of mails)
    record(join(dir, "thread-mail.jsonl"), {
      at: Date.now(),
      words: mail.words,
      subagent: await childRows(run, mail.words),
      mainAgent: await scenarios.rows(host, mail.words),
      copies: relay.deliveries
        .slice(mail.floor)
        .filter(({ session, data }) => session === host.id && data.includes(mail.words))
        .map((delivery) => ({ at: delivery.at, answers: relay.answers(delivery) })),
    });
}

async function onAThread(
  scenarios: PiScenarios,
  dir: string,
  row: string,
  parkMs: number,
  course: (run: Run, mails: Mail[]) => Promise<void>
): Promise<void> {
  const run = await asSetup(setUp(scenarios, dir, row, parkMs));
  const mails: Mail[] = [];
  await thenEvidence(
    dir,
    () => course(run, mails),
    () => forEvidence(dir, () => keep(run, mails))
  );
}

/** A subagent on a worker thread answers a message after its main agent stopped waiting for it. */
export const piThreadAnswersLate = (scenarios: PiScenarios, dir: string): Promise<void> =>
  onAThread(scenarios, dir, "lost-record/pi-thread-answers-late", NEVER_PARKS_MS, async (run, mails) => {
    const { mail, gate } = await sendSlow(run, mails, "answered-late");
    gate.open.resolve();
    await endsAtTheSubagent(run, mail, "After a late answer,");
    await keepsItThere(run, mail, 1, "After a late answer,");
  });

/**
 * The subagent answers late the second copy of a message. While the main session saves that answer, the subagent
 * parks and comes back, and Envoy sends one more copy.
 */
export const piThreadParksInTheSave = (scenarios: PiScenarios, dir: string): Promise<void> =>
  onAThread(scenarios, dir, "lost-record/pi-thread-parks-in-the-save", PARK_MS, async (run, mails) => {
    const { host, thread } = run;
    const when = "After it parked and came back,";
    // A first copy that meets the park would count as one that the subagent had.
    await reached(
      "the idle subagent to park after its task",
      () => courseOf(run, "closed")[0],
      STEP_MS
    );
    await Bun.sleep(1_000);
    const { mail, gate } = await sendSlow(run, mails, "parked-in-the-save", true);
    const further: Mail[] = [];
    await whileSaving(run, mail, () => gate.open.resolve(), async (heldAt) => {
      const parked = await reached(
        "the idle subagent to park while its answer is saved",
        () => courseOf(run, "closed").find(({ at }) => at >= heldAt),
        SILENCE_MS
      );
      await asSetup(
        scenarios.tool(host, "write", {
          i: "Waking a subagent",
          path: `agent://${thread.name}`,
          content: piTag("wakes-the-subagent"),
        })
      );
      const back = await reached(
        "the subagent to come back while its answer is saved",
        () => courseOf(run, "opened").find(({ at }) => at >= parked.at),
        SILENCE_MS
      );
      premise(!back.isMain, "The subagent came back on the main thread");
      await Bun.sleep(250);
      const again = await asSetup(copyOf(run, mail));
      further.push(again);
      mails.push(again);
      const came = await reached(
        "the further copy to reach the program",
        () => asSetup((async () => deliveriesOf(run, again)[0])()),
        SILENCE_MS
      );
      premise(
        came.at - heldAt < SILENCE_MS,
        `The further copy came ${came.at - heldAt} ms into the held save, when the plugin no longer looks at it at once`
      );
      await Bun.sleep(HELD_AFTER_COPY_MS);
      await staysAtTheSubagent(run, mail.words, when);
    });
    await endsAtTheSubagent(run, mail, when);
    for (const copy of further) await endsAtTheSubagent(run, copy, when);
    await keepsItThere(run, mail, 2, when);
  });

/** The main agent ends the subagent while the main session saves the subagent's late answer. */
export const piThreadEndedInTheSave = (scenarios: PiScenarios, dir: string): Promise<void> =>
  onAThread(scenarios, dir, "lost-record/pi-thread-ended-in-the-save", NEVER_PARKS_MS, async (run, mails) => {
    const { host, thread } = run;
    const { mail, gate } = await sendSlow(run, mails, "ended-in-the-save");
    await whileSaving(run, mail, () => gate.open.resolve(), async (heldAt) => {
      await asSetup(
        scenarios.tool(host, "write", { i: "Ending a subagent", path: `proc://${thread.name}/kill` })
      );
      await reached(
        "the subagent to end while its answer is saved",
        () => courseOf(run, "closed").find(({ at }) => at >= heldAt),
        SAVE_LIMIT_MS
      );
      await Bun.sleep(HELD_MS);
    });
    await endsAtTheSubagent(run, mail, "After its end,");
    const copy = await asSetup(copyOf(run, mail));
    mails.push(copy);
    await endsAtTheSubagent(run, copy, "After a further copy,");
    await keepsItThere(run, mail, 1, "After a further copy,");
  });
