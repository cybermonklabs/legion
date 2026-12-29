import assert from "node:assert/strict";
import { randomInt, randomUUID } from "node:crypto";
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { whileHeld } from "./host-records-pi-kill-in-save";
import { asJsonl, piRecords, piRows, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import {
  type Json,
  DeadlineError,
  jsonl,
  matching,
  present,
  record,
  Refusal,
  text,
  until,
} from "./host-records-runtime";

const DONE_BEFORE_THE_SAVE =
  "Envoy was answered done for a task subagent's mail before the subagent's own save was confirmed";
const SHOWN_AGAIN = "The parent was told again of a message whose notice was already saved";
const HOLD = "scripts/e2e/lib/host-records-pi-child-save-hold.ts";
const MODEL = "anthropic/claude-haiku-4-5";
const QUIET_MS = 5_000;
// How long the driver keeps the save unanswered. It is longer than the plugin's own waits for one save (5 and 10
// seconds), and it is no limit of the product.
const LONG_MS = 25_000;
const SETTLE_MS = 180_000;

interface Step {
  readonly tool: string;
  readonly input: Json;
}

interface Child {
  readonly session: string;
  readonly address: string;
  readonly path: string;
}

interface Mail {
  readonly words: string;
  readonly topic: string;
  readonly envelope: Json;
  readonly floor: number;
}

interface Run {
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
  readonly quietMs: number;
}

const parts = (message: Json): Json[] => (Array.isArray(message.content) ? message.content : []);
const toolUses = (messages: readonly Json[]): Json[] =>
  messages.flatMap(parts).filter((part) => part.type === "tool_use");
const quoted = (value: string): string => `'${value.replaceAll("'", "''")}'`;

/** The scripted model of the subagent. It asks for each step's tool once; every other request goes on unchanged. */
class ChildScript {
  readonly url: string;
  readonly asked = new Set<string>();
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
    return fetch(`${this.door}${pathname}${search}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: pathname.endsWith("/messages") ? this.scripted(body) : body,
      signal: request.signal,
    });
  }
  private scripted(body: string): string {
    const input = JSON.parse(body) as Json;
    const messages: Json[] = input.messages ?? [];
    const said = JSON.stringify(messages);
    if (!said.includes(this.childMark) || said.includes(this.parentMark)) return body;
    this.conversations.push(messages);
    const called = new Set(toolUses(messages).map(({ name }) => name));
    const step = this.steps.find(({ tool }) => !called.has(tool));
    const isOffered = (input.tools ?? []).some(({ name }: Json) => name === step?.tool);
    record(this.evidence, { at: Date.now(), step: step?.tool, isOffered, messages });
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
    const counts = this.conversations.map(
      (messages) =>
        messages
          .filter(({ role }) => role === "user")
          .flatMap(({ content }) =>
            typeof content === "string" ? [content] : (content as Json[]).map((part) => text([part]))
          )
          .filter((each) => each.includes(words)).length
    );
    return Math.max(0, ...counts);
  }
}

async function journalAt(host: PiHost, path: string): Promise<string> {
  const rows = await host.sql(
    `select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path=${quoted(path)} union all select 1,start_offset,content from public.omp_session_files_parts where path=${quoted(path)}) p order by kind,start_offset) t`
  );
  return rows.map(({ content }) => content).join("");
}

async function childPath(host: PiHost, session: string): Promise<string> {
  const stem = (await host.sqlTranscriptPath()).replace(/\.jsonl$/, "/");
  const rows = await host.sql(
    `select row_to_json(t) from (select path from public.omp_session_files where starts_with(path,${quoted(stem)}) and right(path,6)='.jsonl') t`
  );
  const own: string[] = [];
  for (const { path } of rows) {
    const header = jsonl(await journalAt(host, path)).find(({ type }) => type === "session");
    if (header?.id === session) own.push(path);
  }
  assert.equal(own.length, 1, `The database holds ${own.length} journals of the subagent ${session}`);
  return own[0]!;
}

async function childRows({ host, child }: Pick<Run, "host" | "child">, words: string): Promise<Json[]> {
  const raw = await journalAt(host, child.path);
  return matching(asJsonl(piRows(raw, child.session)), child.session, words);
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

function holdEvents(host: PiHost): Json[] {
  return jsonl(present(join(host.root, "proof", "child-save-hold.jsonl")));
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
async function holdAnswer(run: Run, words: string): Promise<Fault> {
  await requireHold(run);
  const { host, child } = run;
  const file = join(host.root, "proof", "child-save-hold");
  const floor = holdEvents(host).length;
  writeFileSync(`${file}.next`, JSON.stringify({ session: child.session, words }), { mode: 0o600 });
  renameSync(`${file}.next`, file);
  return {
    tries: async () =>
      holdEvents(host)
        .slice(floor)
        .filter((event) => event.step === "asked" && event.session === child.session && event.words === words)
        .length,
    end: async () => rmSync(file, { force: true }),
  };
}

async function post(
  { scenarios, host }: Pick<Run, "scenarios" | "host">,
  topic: string,
  words: string,
  additions: Json = {}
): Promise<Mail> {
  const floor = scenarios.relay.deliveries.length;
  const { envelope } = await scenarios.relay.publish(host.id, words, additions, topic);
  return { words, topic, envelope, floor };
}

const doneFor = ({ scenarios, host }: Run, { words, floor }: Mail): Json | undefined =>
  scenarios.relay.answered(host.id, words, floor);

async function savedOnce(run: Run, mail: Mail): Promise<void> {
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

async function withoutASave(run: Run, stage: Stage): Promise<Mail[]> {
  const { scenarios, host, dir } = run;
  const mails: Mail[] = [];
  for (const [index, topic] of stage.topics.entries()) {
    const words = piTag(`subagent-${stage.name}-${index}`);
    const isRefused = stage.name === "refused";
    const eventsFloor = holdEvents(host).length;
    const fault = await (isRefused ? refuseSave(run, words) : holdAnswer(run, words)).catch(
      (error: unknown) => {
        throw new Refusal(`Pi child save setup not reached: no fault for "${stage.name}": ${error}`);
      }
    );
    let endedAt = 0;
    try {
      const mail = await post(run, topic, words);
      mails.push(mail);
      const reached = await until(
        "this direct or topic message to reach the task child and meet its save fault",
        async () => {
          const exposures = holdEvents(host).slice(eventsFloor).filter(
            (event) =>
              event.step === "message-end" &&
              event.session === run.child.session &&
              JSON.stringify(event.message?.content).includes(words)
          );
          const tries = await fault.tries();
          const rows = await childRows(run, words);
          if (!isRefused && tries === 0 && doneFor(run, mail) !== undefined)
            throw new Refusal("Pi child save setup not reached: done arrived without an intercepted confirmation");
          return exposures.length > 0 && tries > 0 && (isRefused || rows.length > 0)
            ? { exposures, tries, rows }
            : undefined;
        },
        SETTLE_MS
      ).catch((error: unknown) => {
        const exposures = holdEvents(host).slice(eventsFloor).filter(
          (event) =>
            event.step === "message-end" &&
            event.session === run.child.session &&
            JSON.stringify(event.message?.content).includes(words)
        );
        assert(exposures.length > 0, `The task child never got its mail: ${words}`);
        throw new Refusal(`Pi child save setup not reached: the exposed message never met the fault: ${error}`);
      });
      // No product verdict before this message was exposed and a save actually met the fault.
      if (isRefused && reached.rows.length > 0)
        throw new Refusal("Pi child save setup not reached: the trigger took the line it must refuse");
      if (!isRefused)
        assert.equal(reached.rows.length, 1, "The held message was saved more than once before redelivery");
      const writtenAt = Date.now();
      const parent = await parentSaves(run, `parent-while-${stage.name}-${index}`).catch(
        (error: unknown) => ({ error: String(error) })
      );
      const sibling: Json[] = [];
      for (const [kind, siblingTopic] of [
        ["direct", `notifications.agent.${run.sibling.child.address}`],
        ["topic", run.sibling.topic],
      ] as const) {
        const other = await post(run, siblingTopic, piTag(`other-child-${stage.name}-${index}-${kind}`));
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
      await Bun.sleep(Math.max(0, stage.quietMs - (Date.now() - writtenAt)));
      const original = await scenarios.relay.delivery(host.id, words, mail.floor);
      const redelivery = await scenarios.relay.redeliver(original);
      await until("the running program to receive this message's redelivery", () =>
        scenarios.relay.answers(redelivery).find(({ data }) => data === "received")
      );
      await Bun.sleep(QUIET_MS);
      const exposures = holdEvents(host).slice(eventsFloor).filter(
        (event) =>
          event.step === "message-end" &&
          event.session === run.child.session &&
          JSON.stringify(event.message?.content).includes(words)
      );
      const tries = await fault.tries();
      const saved = await childRows(run, words);
      const early = doneFor(run, mail);
      record(join(dir, "child-save.jsonl"), {
        stage,
        route: index === 0 ? "direct" : "topic",
        words,
        writtenAt,
        readAt: Date.now(),
        tries,
        childPath: run.child.path,
        childRows: saved.length,
        exposures,
        parent,
        sibling,
        original,
        redelivery,
        redeliveryAnswers: scenarios.relay.answers(redelivery),
        parentRecordsOfThisMessage: piRecords(await host.journal()).filter(
          ({ payload }) => payload?.identity?.eventId === mail.envelope.event_id
        ),
        heard: run.script.heard(words),
        early: early === undefined ? [] : [{ delivery: early, answers: scenarios.relay.answers(early) }],
      });
      if (tries === 0)
        throw new Refusal("Pi child save setup not reached: the exact message met no save fault");
      if (isRefused && saved.length > 0)
        throw new Refusal("Pi child save setup not reached: the trigger did not remain in force");
      if (!isRefused)
        assert.equal(saved.length, 1, "The held message's saved row changed during redelivery");
      assert.equal(early, undefined, `${DONE_BEFORE_THE_SAVE} (${stage.name})`);
      assert(!("error" in parent), `The parent's mail stopped behind its child's save: ${parent.error}`);
      assert.equal(sibling.length, 2);
      for (const other of sibling) {
        assert(!("error" in other), `Another task child's ${other.kind} mail stopped: ${other.error}`);
        assert.equal(other.rows.length, 1);
        assert.equal(other.heard, 1);
      }
      assert.equal(exposures.length, 1, "The task child was exposed to the unanswered message twice");
      assert(run.script.heard(words) <= 1, "The task child's model received the unanswered message twice");
    } finally {
      endedAt = Date.now();
      await fault.end();
    }
    const mail = mails.at(-1)!;
    await savedOnce(run, mail);
    const delivery = doneFor(run, mail)!;
    record(join(dir, "child-save.jsonl"), {
      stage: stage.name,
      words,
      endedAt,
      settled: { delivery, answers: scenarios.relay.answers(delivery) },
    });
  }
  return mails;
}

async function copied({ scenarios, host }: Run, mail: Mail): Promise<void> {
  const { relay } = scenarios;
  const floor = relay.deliveries.length;
  const { ack } = await relay.publish(host.id, mail.words, mail.envelope, mail.topic);
  const copy = await relay.copyAt(host.id, ack.seq, floor);
  await until(
    `Envoy to be answered done for the copy of ${mail.words}`,
    () => relay.answers(copy).find(({ data }) => data === "done"),
    SETTLE_MS
  );
}

async function startChildren(
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  topic: string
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
      { tool: "yield", input: { data: { ready: true } } },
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
        { tool: "yield", input: { data: { ready: true } } },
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
    "  agentIdleTtlMs: 0",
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
  const children: Child[] = [];
  for (const script of scripts) {
    await until(
      "the real task child to end its scripted work",
      () => (script.result("envoy_subscribe") !== undefined && script.asked.has("yield") ? true : undefined),
      120_000,
      () => [...script.asked]
    ).catch((error: unknown) => {
      throw new Refusal(`Pi child save setup not reached: the task child never became ready: ${error}`);
    });
    const { session_id: address, subagent } = JSON.parse(script.result("envoy_whoami") ?? "{}");
    if (typeof address !== "string" || !address.startsWith("subagent~"))
      throw new Refusal(`Pi child save setup not reached: the task child has no Envoy address: ${address}`);
    const session: string = subagent?.session_id;
    if (!session || session === host.id)
      throw new Refusal("Pi child save setup not reached: the task child has no session of its own");
    children.push({ session, address, path: await childPath(host, session) });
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

async function openChild(
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  topic: string
): Promise<{ readonly run: Run; readonly before: readonly Mail[] }> {
  const run = await startChildren(scenarios, host, dir, topic).catch((error: unknown) => {
    throw new Refusal(`Pi child save setup not reached: ${error}`);
  });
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
    parent: { session: host.id, path: await host.sqlTranscriptPath() },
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
    throw new Refusal("lost-record/pi-child-save uses the real local Pi program on PostgreSQL");
  const host = scenarios.pi(dir, { storage: "sql", tools: ["task"] });
  const topic = teamTopic("subagent-save");
  const { run, before } = await openChild(scenarios, host, dir, topic);
  try {
    const direct = `notifications.agent.${run.child.address}`;
    const stages: readonly Stage[] = [
      { name: "refused", topics: [direct, topic], quietMs: 3 * QUIET_MS },
      { name: "unanswered", topics: [direct, topic], quietMs: QUIET_MS },
      { name: "unanswered-for-long", topics: [direct, topic], quietMs: LONG_MS },
    ];
    const mails = [...before];
    for (const stage of stages) mails.push(...(await withoutASave(run, stage)));
    for (const mail of mails) await copied(run, mail);
    const fresh = await post(run, direct, piTag("subagent-new-mail-after-its-store-answers"));
    await savedOnce(run, fresh);
    await until("the subagent's model to read the new message", () =>
      run.script.heard(fresh.words) > 0 ? true : undefined
    );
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
  } finally {
    writeFileSync(join(dir, "program.log"), host.programLog(), { mode: 0o600 });
    writeFileSync(
      join(dir, "child-save-hold.jsonl"),
      present(join(host.root, "proof", "child-save-hold.jsonl")),
      { mode: 0o600 }
    );
    await journalAt(host, run.child.path).then(
      (raw) => writeFileSync(join(dir, "subagent-journal.jsonl"), raw, { mode: 0o600 }),
      (error: unknown) => record(join(dir, "capture-failures.jsonl"), { error: String(error) })
    );
    await journalAt(host, run.sibling.child.path).then(
      (raw) => writeFileSync(join(dir, "other-subagent-journal.jsonl"), raw, { mode: 0o600 }),
      (error: unknown) => record(join(dir, "capture-failures.jsonl"), { error: String(error) })
    );
  }
}

/**
 * The program is killed after the notice of an ended subagent's first message is saved, and before that message's
 * record is. After the start, a second message for the same subagent joins the first one's group.
 */
export async function piEndedChild(scenarios: PiScenarios, dir: string): Promise<void> {
  if (scenarios.selection.placement !== "local")
    throw new Refusal("lost-record/pi-ended-child uses the real local Pi program on PostgreSQL");
  const { relay } = scenarios;
  const host = scenarios.pi(dir, { storage: "sql", tools: ["task"] });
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
    // No child session lives in the restarted program, so its restored address is ended.
    await host.kill();
    await host.start(true);
    const id = randomUUID();
    const hold = await host.holdSave([id, '"kind":"completion"']).catch((error: unknown) => {
      throw new Refusal(`Pi ended child setup not reached: no completion-write hold: ${error}`);
    });
    const first = await whileHeld(hold, async () => {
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
        held,
        rows,
        completion,
        done: doneFor(run, mail),
      });
      if (!held && completion.length > 0)
        throw new Refusal("Pi ended child setup not reached: the completion hold missed its write");
      // Candidate notice-before-completion and premature-done faults remain behavior failures.
      assert.equal(rows.length, 1, "No one saved notice before attempting A's completion");
      assert.equal(doneFor(run, mail), undefined, "The first message was answered done before its record was saved");
      if (!held)
        throw new Refusal("Pi ended child setup not reached: no intercepted completion write");
      await host.kill();
      return mail;
    });
    assert.equal((await scenarios.rows(host, first.words)).length, 1, "No one saved notice");
    assert.equal((await recordsOf(first)).length, 0, "The first message's record was saved");
    assert.equal(doneFor(run, first), undefined, "The first message was answered done");
    await host.saveJournal(join(dir, "parent-journal-at-the-kill.jsonl"));
    const previousPid = (holdEvents(host).findLast((event) => event.session === host.id))?.pid;
    await host.start(true);
    const { pid } = await host.state();
    assert.notEqual(pid, previousPid, "The ended-child restart reused the old program");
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
    if (!qualified)
      throw new Refusal(
        "Pi ended child setup not reached: no real restarted-program B tell group was observed before B's host notice"
      );
    assert.equal(firstRows.length, 1, SHOWN_AGAIN);
    assert(!jointNotice, SHOWN_AGAIN);
    for (const mail of [first, second])
      assert.equal((await recordsOf(mail)).length, 1, `No one record of ${mail.words}`);
    for (const mail of [first, second]) {
      await copied(run, mail);
      assert.equal((await scenarios.rows(host, mail.words)).length, 1, SHOWN_AGAIN);
    }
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
