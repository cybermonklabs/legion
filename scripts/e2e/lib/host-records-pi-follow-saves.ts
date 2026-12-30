import assert from "node:assert/strict";
import { randomInt } from "node:crypto";
import { renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import type { PiHost } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { DeadlineError, type Json, jsonl, present, record, Refusal, text, until } from "./host-records-runtime";

const HOLD = "scripts/e2e/lib/host-records-pi-child-save-hold.ts";
const RECORD_ENTRY = "envoy-host-record";
/** The plugin's own limit for a follow's save. An older build has no file to import it from. */
const SAVE_LIMIT_MS = 3_000;
/** Less than one more limit, so a call that waits the limit twice is late. */
const MARGIN_MS = 2_900;
/** A machine on which a call takes longer while the store answers is too slow for the margin. */
const ORDINARY_MS = 1_000;
const ANSWER_MS = 30_000;
const LISTENER_MS = 1_000;
const FAULT_MS = 10_000;
const STEP_MS = 60_000;
const QUIET_MS = 5_000;

type Tool = "envoy_subscribe" | "envoy_unsubscribe";
type Mode = "unanswered" | "refused";
type Storage = "file" | "sql";

/** The session's store gives its records no answer, or refuses them. */
interface Fault {
  /** Whether a save of the records has met the fault. */
  readonly isMet: () => Promise<boolean>;
  /** Whether a save of the records got through since the fault began. */
  readonly isPassed: () => Promise<boolean>;
  readonly end: () => Promise<void>;
}

/** A topic's name says what the agent does with it last. `ordinary` is left before the fault. */
interface Topics {
  readonly ordinary: string;
  readonly taken: string;
  readonly left: string;
  readonly takenBack: string;
  readonly leftAgain: string;
}

interface Run {
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly mode: Mode;
  readonly topics: Topics;
}

interface Answer {
  readonly tool: Tool;
  readonly topic: string;
  readonly ms: number;
  /** Undefined when the tool gave none in `ANSWER_MS`. */
  readonly words: string | undefined;
}

const behaviour: Readonly<Record<Mode, string>> = {
  unanswered: "gave no answer",
  refused: "refused each save",
};
export const quoted = (value: string): string => `'${value.replaceAll("'", "''")}'`;
const saysNotSaved = (words: string): boolean => /\bnot saved yet\b/i.test(words);

export function selectedStorage(row: string): Storage {
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  if (storage !== "file" && storage !== "sql")
    throw new Refusal(
      `${row} needs HOST_RECORDS_PI_STORAGE=file or sql, not ${JSON.stringify(storage)}`
    );
  return storage;
}

/** Answers undefined where `read` comes too late, so that the caller says what is wrong. */
export async function orNothing<T>(
  what: string,
  read: () => T | undefined | Promise<T | undefined>,
  ms: number
): Promise<T | undefined> {
  try {
    return await until(what, read, ms);
  } catch (error) {
    if (error instanceof DeadlineError) return undefined;
    throw error;
  }
}

/** Work that only adds evidence. Its failure is noted beside the evidence, and is no verdict. */
export async function forEvidence(dir: string, collect: () => Promise<void>): Promise<void> {
  try {
    await collect();
  } catch (error) {
    record(join(dir, "evidence-failures.jsonl"), { at: Date.now(), error: String(error) });
  }
}

/** Collects evidence behind a verdict of either kind, so that it cannot stand in the verdict's place. */
export async function thenEvidence<T>(
  dir: string,
  judge: () => Promise<T>,
  collect: () => Promise<void>
): Promise<T> {
  try {
    return await judge();
  } finally {
    await forEvidence(dir, collect);
  }
}

/** Ends a fault behind the work under it. Where both fail, the work's own sentence stands. */
export async function thenEnds(
  dir: string,
  work: () => Promise<void>,
  end: () => Promise<void>
): Promise<void> {
  try {
    await work();
  } catch (error) {
    await forEvidence(dir, end);
    throw error;
  }
  await asSetup(end());
}

/** The topics that the listener has for the session, or undefined where it does not say. */
async function listenedTopics({ scenarios, host }: Run): Promise<readonly string[] | undefined> {
  try {
    return await scenarios.topics(host.id);
  } catch (error) {
    record(join(host.dir, "listener-gave-no-topics.jsonl"), { at: Date.now(), error: String(error) });
    return undefined;
  }
}

/** The topics that the session's stored records say it follows. */
async function recordedTopics(scenarios: PiScenarios, host: PiHost): Promise<ReadonlySet<string>> {
  const topics = new Set<string>();
  for (const { payload } of await scenarios.records(host, "follow-change")) {
    const isWhole = payload.operation === "replace";
    if (isWhole) topics.clear();
    for (const topic of payload.removed?.topics ?? []) topics.delete(topic);
    for (const topic of (isWhole ? payload.topics : payload.added?.topics) ?? []) topics.add(topic);
  }
  return topics;
}

const holdEvents = (host: PiHost): Json[] =>
  jsonl(present(join(host.root, "proof", "child-save-hold.jsonl")));

/** Faults each confirmation of the session's saves. A line can already stand in the file then. */
async function faultOfTheFile({ scenarios, host, mode }: Run): Promise<Fault> {
  const { pid } = await host.state();
  premise(
    holdEvents(host).some(
      (event) => event.pid === pid && event.session === host.id && event.step === "installed"
    ),
    "The hold of the session's confirmations is not installed in this program"
  );
  const words = piTag("in-the-conversation-before-the-fault");
  await scenarios.take(host, words);
  const file = join(host.root, "proof", "child-save-hold");
  const floor = holdEvents(host).length;
  writeFileSync(`${file}.next`, JSON.stringify({ session: host.id, words, mode }), { mode: 0o600 });
  renameSync(`${file}.next`, file);
  const isSeen = (...steps: readonly string[]): boolean =>
    holdEvents(host)
      .slice(floor)
      .some((event) => event.session === host.id && steps.includes(event.step));
  return {
    isMet: async () => isSeen(mode === "refused" ? "refused" : "asked"),
    isPassed: async () => isSeen("answered", "confirmed"),
    end: async () => rmSync(file),
  };
}

/** PostgreSQL holds or refuses each piece of the session's journal that brings records. */
async function faultOfPostgres({ scenarios, host, mode, topics }: Run): Promise<Fault> {
  const isPassed = async (): Promise<boolean> =>
    (await recordedTopics(scenarios, host)).has(topics.taken);
  if (mode === "unanswered") {
    const { isHeld, release } = await host.holdSave([RECORD_ENTRY]);
    return { isMet: isHeld, isPassed, end: release };
  }
  const name = `host_records_follows_${randomInt(1, 2 ** 31)}`;
  const tries = `public.${name}_tries`;
  const path = quoted(await host.sqlTranscriptPath());
  const action = `for each row execute function public.${name}()`;
  await host.sql(
    `create sequence ${tries}; create function public.${name}() returns trigger language plpgsql as $$ begin if new.path = ${path} and position(${quoted(RECORD_ENTRY)} in new.content) > 0 then perform nextval('${tries}'); raise exception 'host-records refuses this save of the records'; end if; return new; end $$; create trigger ${name} before insert or update of content on public.omp_session_files_parts ${action}; create trigger ${name} before insert or update of content on public.omp_session_files ${action}`
  );
  return {
    // A sequence keeps its count when the transaction that moved it is refused.
    isMet: async () => {
      const [row] = await host.sql(`select json_build_object('isMet', is_called) from ${tries}`);
      return row?.isMet === true;
    },
    isPassed,
    end: async () => {
      await host.sql(`drop function public.${name}() cascade; drop sequence ${tries}`);
    },
  };
}

function resultAfter(messages: readonly Json[], marker: string): string | undefined {
  const from = messages.findIndex(({ content }) => text(content).includes(marker));
  const result = messages
    .slice(from + 1)
    .flatMap(({ content }) => (Array.isArray(content) ? (content as Json[]) : []))
    .find(({ type }) => type === "tool_result");
  return result === undefined ? undefined : text(result.content);
}

/** The agent calls one of the plugin's tools. The time runs from the model's call to the model's next request. */
async function called({ scenarios, host }: Run, tool: Tool, topic: string): Promise<Answer> {
  const { door } = scenarios;
  const marker = piTag("follow-call");
  const input = { topics: [topic] };
  const calls = (): Json[] => jsonl(present(door.evidence));
  const floor = calls().length;
  await asSetup(scenarios.tool(host, tool, input, marker));
  const asked = await reached(
    `the model to call ${tool}`,
    () =>
      calls()
        .slice(floor)
        .find((call) => call.tool === tool && call.input === JSON.stringify(input)),
    STEP_MS
  );
  premise(asked.offered, `Oh My Pi does not offer ${tool} to the agent`);
  const given = await orNothing(
    `the answer of ${tool}`,
    () => {
      const request = door.requests(marker)[0];
      const words = request && resultAfter(request.input.messages, marker);
      return words === undefined ? undefined : { at: request!.at as number, words };
    },
    ANSWER_MS
  );
  const answer: Answer = {
    tool,
    topic,
    ms: (given?.at ?? Date.now()) - asked.at,
    words: given?.words,
  };
  record(join(host.dir, "follow-calls.jsonl"), { at: Date.now(), ...answer });
  return answer;
}

/** The agent changes what it follows while the records answer, and they hold the change. */
async function changedAndSaved(run: Run, tool: Tool, topic: string): Promise<void> {
  const { scenarios, host } = run;
  const isFollowed = tool === "envoy_subscribe";
  const { words, ms } = await called(run, tool, topic);
  premise(
    words !== undefined && ms < ORDINARY_MS,
    `This machine took ${ms} ms for ${tool} while the session's records answer, which is too slow for this row`
  );
  assert(
    !saysNotSaved(words),
    `The answer of ${tool} says that the change is not saved although the session's records answer: ${words}`
  );
  await asSetup(scenarios.awaitFollow(host.id, topic, isFollowed));
  await reached(
    `the session's records to hold what ${tool} changed`,
    async () =>
      (await recordedTopics(scenarios, host)).has(topic) === isFollowed ? true : undefined,
    STEP_MS
  );
}

async function changedWithoutASave(run: Run, fault: Fault, tool: Tool, topic: string): Promise<void> {
  const { mode } = run;
  const isFollowed = tool === "envoy_subscribe";
  const { words, ms } = await called(run, tool, topic);
  await reached(
    "a save of the session's records to meet the fault",
    async () => ((await asSetup(fault.isMet())) ? true : undefined),
    FAULT_MS
  );
  premise(
    !(await asSetup(fault.isPassed())),
    `A save of the session's records got through while its store ${behaviour[mode]}`
  );
  assert(
    words !== undefined && ms <= SAVE_LIMIT_MS + MARGIN_MS,
    `${tool} kept the agent's turn waiting for ${ms} ms while the session's store ${behaviour[mode]}`
  );
  assert(
    saysNotSaved(words),
    `The answer of ${tool} does not say that the change is not saved yet while the session's store ${behaviour[mode]}: ${words}`
  );
  let listened: readonly string[] | undefined;
  const isAtTheListener = await orNothing(
    `the listener to have the change of ${topic}`,
    async () => {
      listened = await listenedTopics(run);
      return listened?.includes(topic) === isFollowed ? true : undefined;
    },
    LISTENER_MS
  );
  premise(listened !== undefined, "The listener does not say which topics the session follows");
  assert(
    isAtTheListener,
    `By the time ${tool} answered, the listener did not have the change, while the session's store ${behaviour[mode]}`
  );
}

/** Publishes one post on a topic, and answers its words. */
async function postedOn({ scenarios, host }: Run, topic: string, name: string): Promise<string> {
  const words = piTag(name);
  await asSetup(scenarios.relay.publish(host.id, words, {}, topic));
  return words;
}

async function lastChangesStand(run: Run): Promise<void> {
  const { scenarios, host, mode, topics } = run;
  const during = `while the session's store ${behaviour[mode]}`;
  let listened: readonly string[] | undefined;
  const isBack = await orNothing(
    "the restarted session to follow its topics",
    async () => {
      listened = await listenedTopics(run);
      return [topics.taken, topics.takenBack].every((topic) => listened?.includes(topic))
        ? true
        : undefined;
    },
    STEP_MS
  );
  premise(listened !== undefined, "The listener does not say which topics the restarted session follows");
  assert(isBack, `A topic that the agent followed last ${during} is not followed after a restart`);
  const unwanted = [
    await postedOn(run, topics.left, "on-the-topic-left"),
    await postedOn(run, topics.leftAgain, "on-the-topic-left-again"),
  ];
  const wanted = [
    await postedOn(run, topics.taken, "on-the-topic-taken"),
    await postedOn(run, topics.takenBack, "on-the-topic-taken-back"),
  ];
  const rowsOf = async (words: string): Promise<number> => (await scenarios.rows(host, words)).length;
  await orNothing(
    "the posts on the followed topics to show",
    async () => ((await Promise.all(wanted.map(rowsOf))).every((rows) => rows > 0) ? true : undefined),
    2 * STEP_MS
  );
  await Bun.sleep(QUIET_MS);
  const now = await reached(
    "the listener to say which topics the restarted session follows",
    () => listenedTopics(run),
    STEP_MS
  );
  assert(
    ![topics.left, topics.leftAgain].some((topic) => now.includes(topic)),
    `A topic that the agent left last ${during} is followed again after a restart`
  );
  for (const words of wanted)
    assert.equal(
      await rowsOf(words),
      1,
      `A post on a topic that the agent followed last ${during} does not show once after a restart`
    );
  for (const words of unwanted)
    assert.equal(
      await rowsOf(words),
      0,
      `A post on a topic that the agent left last ${during} shows after a restart`
    );
}

async function stage(scenarios: PiScenarios, host: PiHost, mode: Mode): Promise<void> {
  const topics: Topics = {
    ordinary: teamTopic(`${mode}-ordinary`),
    taken: teamTopic(`${mode}-taken`),
    left: teamTopic(`${mode}-left`),
    takenBack: teamTopic(`${mode}-taken-back`),
    leftAgain: teamTopic(`${mode}-left-again`),
  };
  const run: Run = { scenarios, host, mode, topics };
  for (const [tool, topic] of [
    ["envoy_subscribe", topics.left],
    ["envoy_subscribe", topics.takenBack],
    ["envoy_subscribe", topics.ordinary],
    ["envoy_unsubscribe", topics.ordinary],
  ] as const)
    await changedAndSaved(run, tool, topic);
  const fault = await asSetup(host.storage === "file" ? faultOfTheFile(run) : faultOfPostgres(run));
  await thenEnds(
    host.dir,
    async () => {
      for (const [tool, topic] of [
        ["envoy_subscribe", topics.taken],
        ["envoy_unsubscribe", topics.takenBack],
        ["envoy_subscribe", topics.takenBack],
        ["envoy_subscribe", topics.leftAgain],
        ["envoy_unsubscribe", topics.leftAgain],
        ["envoy_unsubscribe", topics.left],
      ] as const)
        await changedWithoutASave(run, fault, tool, topic);
    },
    fault.end
  );
  await thenEvidence(
    host.dir,
    async () => {
      const isRecorded = await orNothing(
        "the session's records to hold the last changes",
        async () => {
          const now = await recordedTopics(scenarios, host);
          return now.has(topics.taken) &&
            now.has(topics.takenBack) &&
            !now.has(topics.left) &&
            !now.has(topics.leftAgain)
            ? true
            : undefined;
        },
        STEP_MS
      );
      assert(
        isRecorded,
        `The session's records do not hold the agent's last changes although its store answers again after it ${behaviour[mode]}`
      );
    },
    async () => {
      scenarios.note(host, `follow-saves-${mode}`, {
        storage: host.storage,
        topics,
        recorded: [...(await recordedTopics(scenarios, host))],
        registered: await scenarios.topics(host.id),
      });
      await host.capture(`follow-saves-${mode}`);
    }
  );
  await asSetup(scenarios.restart(host));
  await lastChangesStand(run);
}

/** The agent follows and leaves topics while the session's records are not saved. No call may keep its turn waiting for them. */
export async function piFollowSaves(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir, { storage: selectedStorage("follows/pi-saves-refused"), tools: ["envoy_unsubscribe"] });
  if (host.storage === "file") host.extensionsBefore = [join(scenarios.rig.root, HOLD)];
  await asSetup(host.start());
  await stage(scenarios, host, "unanswered");
  await stage(scenarios, host, "refused");
}
