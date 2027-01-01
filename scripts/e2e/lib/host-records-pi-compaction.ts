import assert from "node:assert/strict";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, record, Refusal, text } from "./host-records-runtime";

const STEP_MS = 60_000;
const COMES_WITHIN_MS = 30_000;
const QUIET_MS = 10_000;
/** The rig's heartbeat comes every second, so several fall into each of these. */
const MESSAGE_WAITS_MS = 3_000;
const SUMMARY_WAITS_MS = 6_000;

const SKILL = "host-records-skill";
/** A compaction that asks the model for its summary, and keeps nothing but the newest message. */
const ASKS_THE_MODEL = "compaction:\n  methodOrder:\n    - soft\n  keepRecentTokens: 1\n";
const SUMMARY_REQUEST = "<conversation>";
/** What the plugin and Dispatch say of a message that they do not count as read. */
const SAYS_IT_DID_NOT_RUN = /cannot tell|not known|unknown|not run|did not|withdr[ae]w|t(?:ook|aken) back|nothing was sent/i;

type Kind = "skill" | "text";
type Mode = "aside" | "steer";

async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(100)) if (await read()) return true;
  return read();
}
async function orRefuse(what: string, read: () => boolean | Promise<boolean>, ms = STEP_MS): Promise<void> {
  if (!(await soon(read, ms))) throw new Refusal(what);
}

/**
 * The agent works, and a message of a person waits behind its turn. The person compacts the session, which cuts the turn off and asks the model
 * for a summary. That answer takes a while, and the plugin's heartbeat comes several times meanwhile. The message reaches the agent once.
 */
async function compactionMeetsAMessage(scenarios: PiScenarios, dir: string, storage: "file" | "sql", kind: Kind, mode: Mode): Promise<void> {
  const { door, model, relay } = scenarios;
  const host: PiHost = scenarios.pi(join(dir, `${storage}-${kind}-${mode}`), { storage, skills: true });
  const ofTheSkill = piTag("words-of-the-skill");
  host.files["agent/config.yml"] = ASKS_THE_MODEL;
  host.files[`agent/skills/${SKILL}/SKILL.md`] = `---\nname: ${SKILL}\ndescription: Answers a person of the test rig.\n---\n\n${ofTheSkill}\n`;
  const unwatch = relay.watchTurns(host.id);
  const earlier = piTag("an-earlier-turn");
  const words = piTag("meets-a-compaction");
  const lastOf = (request: Json): string => text(request.input.messages.findLast((message: Json) => message.role === "user")?.content);
  const requestsWith = (marker: string): Json[] => door.requests(marker).filter((request) => !lastOf(request).includes(SUMMARY_REQUEST));
  const summaryRequests = (): Json[] => door.requests(earlier).filter((request) => lastOf(request).includes(SUMMARY_REQUEST));
  // A skill's prompt is a line of its own kind in the journal, so the rows of the other schedules do not show it.
  const lines = async (marker: string): Promise<Json[]> =>
    piEntries(await host.journal()).filter(
      (entry) =>
        (entry.type === "custom_message" || (entry.type === "message" && entry.message?.role === "user")) && JSON.stringify(entry).includes(marker)
    );
  const isRun = (request: Json, marker: string): boolean =>
    request.input.messages.some((message: Json) => {
      const whole = JSON.stringify(message);
      return whole.includes(marker) && (kind === "text" || whole.includes(ofTheSkill));
    });
  const said = async (id: string): Promise<string[]> => {
    const { attempts, replies } = await scenarios.told(host, id);
    return [...new Set([...replies, ...attempts.map(({ error }) => error)].filter((each): each is string => !!each))];
  };
  const body = (marker: string): string => (kind === "skill" ? `/skill:${SKILL} ${marker}` : marker);
  let held: string | undefined;
  try {
    await host.start();
    await host.prompt(`${earlier} ${"An earlier turn says this. ".repeat(200)}`);
    await orRefuse("The earlier turn did not end", async () => door.requests(earlier).length > 0 && (await host.state()).settled === true);
    // The same words at rest show that this session runs them at all.
    const atRest = piTag("at-rest");
    await scenarios.personMail(host, body(atRest), "steer", atRest);
    await orRefuse("The session does not run such a message at all", () => requestsWith(atRest).some((request) => isRun(request, atRest)));
    await orRefuse("The turn at rest did not end", async () => (await host.state()).settled === true);
    const { busy } = await scenarios.busyTurn(host);
    held = busy;
    const ofTheBusyTurn = door.requests(busy).at(-1)!;
    const { id, delivery } = await scenarios.personMail(host, body(words), mode, words);
    await orRefuse("The plugin did not hand the message to Oh My Pi", () =>
      host.programLog().split("\n").some((line) => line.includes("envoy: typed input submitted") && line.includes(id))
    );
    await Bun.sleep(MESSAGE_WAITS_MS);
    const before = { lines: (await lines(words)).length, requests: requestsWith(words).length, queued: (await host.state()).queued as number };

    model.hold(earlier);
    const startedAt = Date.now();
    let compaction: { refused: string | null; endedAfterMs: number } | undefined;
    const compacting = host
      .omp({ type: "compact" })
      .then(() => null, (error: unknown) => String(error).slice(0, 300))
      .then((refused) => {
        compaction = { refused, endedAfterMs: Date.now() - startedAt };
      });
    await orRefuse("The compaction did not cut the turn", () => ofTheBusyTurn.abortedAt !== undefined || compaction !== undefined);
    model.release(busy);
    held = undefined;
    await orRefuse("The compaction asked the model for no summary", () => summaryRequests().length > 0 || compaction !== undefined);
    const askedAfterMs = summaryRequests().length > 0 ? Date.now() - startedAt : null;
    await Bun.sleep(SUMMARY_WAITS_MS);
    const endedEarly = compaction !== undefined;
    const duringIt = {
      lines: (await lines(words)).length,
      requests: requestsWith(words).length,
      said: await said(id),
      // The plugin gives a message back to the listener when its heartbeat finds the session at rest.
      gaveBack: relay.answers(delivery).filter(({ data }) => data === "nak").map(({ at }) => (at as number) - startedAt),
    };
    const releasedAfterMs = Date.now() - startedAt;
    model.release(earlier);
    await orRefuse("The compaction did not end", () => compaction !== undefined);
    await compacting;
    await soon(async () => requestsWith(words).length > 0 && (await lines(words)).length > 0, COMES_WITHIN_MS);
    await Bun.sleep(QUIET_MS);
    const requests = requestsWith(words).map((request) => ({
      afterMs: request.at - startedAt,
      isTheSkill: isRun(request, words),
      last: lastOf(request).slice(0, 160),
    }));
    const afterwards = { lines: (await lines(words)).length, said: await said(id) };
    await host.capture("after-the-compaction");

    await scenarios.restart(host);
    const copy = await relay.deliverDirectly(host.id, delivery.data);
    const isCopyDone = await soon(() => relay.answers(copy).some(({ data }) => data === "done"), STEP_MS);
    await Bun.sleep(QUIET_MS);
    const rows = await lines(words);
    const afterARestart = { lines: rows.length, requests: requestsWith(words).length, said: await said(id) };
    const seen = {
      storage,
      kind,
      mode,
      id,
      before,
      compaction,
      busyTurnCutAfterMs: ofTheBusyTurn.abortedAt === undefined ? null : ofTheBusyTurn.abortedAt - startedAt,
      askedAfterMs,
      releasedAfterMs,
      duringIt,
      requests,
      afterwards,
      isCopyDone,
      afterARestart,
      kinds: (await scenarios.records(host, "completion")).filter(({ payload }) => payload.identity.person?.id === id).map(({ payload }) => payload.outcome.kind),
      row: rows.map((entry) => ({ type: entry.type, customType: entry.customType ?? null, said: JSON.stringify(entry.content ?? entry.message?.content).slice(0, 160) })),
    };
    record(join(dir, "compaction-meets-a-message.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final");
    const whole = JSON.stringify(seen);
    if (before.lines > 0 || before.requests > 0) throw new Refusal(`The agent had read the message before the compaction: ${whole}`);
    if (seen.busyTurnCutAfterMs === null) throw new Refusal(`The compaction cut no turn: ${whole}`);
    if (compaction!.refused !== null) throw new Refusal(`Oh My Pi refused the compaction: ${whole}`);
    if (askedAfterMs === null || endedEarly) throw new Refusal(`The compaction did not wait for its summary: ${whole}`);
    if (kind === "skill" && requests.length > 0 && !requests.some(({ isTheSkill }) => isTheSkill))
      throw new Refusal(`Oh My Pi did not run the message as a skill: ${whole}`);
    const faults: string[] = [];
    if (requests.length === 0) faults.push(afterARestart.requests > 0 ? "The message came only after a restart" : "The message is lost");
    if (requests.length > 0 && afterwards.lines === 0) faults.push("The message is not in the conversation");
    if (afterwards.lines > 1) faults.push(`The message stands in the conversation ${afterwards.lines} times`);
    else if (afterARestart.lines > 1) faults.push(`The message stands in the conversation ${afterARestart.lines} times after a restart`);
    if ([...afterwards.said, ...afterARestart.said].some((each) => SAYS_IT_DID_NOT_RUN.test(each))) faults.push("The person reads that the message did not run, or may not have run");
    if (!isCopyDone) faults.push("The session gave the message's copy no answer");
    assert(faults.length === 0, `${faults.join("; ")}: ${whole}`);
  } finally {
    model.release(earlier);
    if (held !== undefined) model.release(held);
    unwatch();
  }
}

export async function piCompactionMeetsAMessage(scenarios: PiScenarios, dir: string): Promise<void> {
  const errors: unknown[] = [];
  for (const [storage, kind, mode] of [
    ["file", "skill", "aside"],
    ["sql", "skill", "aside"],
    ["file", "text", "aside"],
    ["file", "skill", "steer"],
  ] as const)
    try {
      await compactionMeetsAMessage(scenarios, dir, storage, kind, mode);
    } catch (error) {
      errors.push(
        new (error instanceof Refusal ? Refusal : Error)(`${storage}, ${kind}, ${mode}: ${error instanceof Error ? error.message : String(error)}`)
      );
    }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}
