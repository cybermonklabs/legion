import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { CodexHost } from "./host-records-codex-host";
import { freeze, inspect, signal } from "./host-records-codex-process";
import { shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { strict as assert } from "node:assert";
import { arrives, asks, endsUnreadOnNative, gapsOnNative, judged, MAIL_MS, type NativeSession, originOnNative, shows, storesOf, told } from "./host-records-native-checks";
import { losesItsRecord } from "./host-records-native-lost-record";
import { quietCardsOnNative } from "./host-records-native-quiet";
import { losesAProject, movesThereAndBack, writesToARoleOnTheRelay, stopsOnNative } from "./host-records-native-moves";
import { LATE_COPY_MS, marker, registersForThePodOf, servicesOf } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const ENDS_MS = 60_000;
/** The agent reads the host's lines at a tool call. A word that already has the agent use a tool keeps its own. */
const withATool = (words: string): string => (/^HOST-RECORDS-(FOLLOW|ROLE|TELL):/.test(words) ? words : `${words} HOST-RECORDS-TOOL:${randomUUID()}:1`);

/** Ends Codex itself by SIGTERM, and then clears what the case started beside it. */
async function stopsInOrder(host: CodexHost): Promise<Json> {
  const pid = host.engine();
  const from = Date.now();
  try {
    process.kill(pid, "SIGTERM");
    await until("Codex to end by itself", () => ([undefined, "Z"].includes(inspect(pid)?.state) ? true : undefined), ENDS_MS).catch((error: unknown) => {
      throw new Refusal(`Codex did not end at SIGTERM: ${String(error).slice(0, 600)}`);
    });
    await until("the plugin's process to end by itself", () => (host.pluginProcesses().length === 0 ? true : undefined), ENDS_MS).catch((error: unknown) => {
      throw new Refusal(`The plugin's process outlives Codex: ${String(error).slice(0, 600)}`);
    });
    const ended = { ms: Date.now() - from, pane: await host.paneEnd().catch(String) };
    console.log(`native-stop-in-order ${JSON.stringify(ended)}`);
    return ended;
  } finally {
    await host.kill();
  }
}

/**
 * Codex in a terminal. Codex names a thread only once a person has written in it, so the broker hears of it then. Under `podSession` the session has the id
 * that its pod gave. `podOf` is the host that ran in the same pod before, whose registration stands.
 */
function codexNative(scenarios: CodexScenarios, dir: string, podSession?: string, podOf?: CodexHost): NativeSession & { readonly host: CodexHost } {
  servicesOf(scenarios);
  const { rig, relay, model } = scenarios;
  const host = scenarios.host(dir, undefined, undefined, undefined, podSession);
  if (podOf !== undefined) host.isInThePodOf(podOf);
  const requests = (words: string): number => model.requests.filter(({ whole }) => whole.includes(words)).length;
  const registers = (): Promise<number> => registersForThePodOf(rig.realServices!, { dir: host.dir, id: host.machine }, host.id);
  const threadOf = (session: string): string => (session === host.id ? host.thread : session);
  const log = (): string => JSON.stringify(host.pluginState().said).slice(-3_000);
  let first = "";
  return {
    host,
    rig,
    relay,
    dir: host.dir,
    id: () => host.id,
    begin: async () => {
      await host.start(undefined, false);
      first = host.thread;
      if (podOf === undefined) await registers();
    },
    resume: () => host.resume(false),
    prompt: (words) => host.prompt(withATool(words)),
    kill: () => host.kill(),
    onRelay: (isOnRelay) => {
      host.environment = isOnRelay ? { ENVOY_NATIVE_NATS_URL: undefined } : {};
    },
    stopInOrder: () => stopsInOrder(host),
    heldTurn: async () => {
      const busy = marker("holds-the-turn");
      model.hold(busy);
      const release = (): void => model.release(busy);
      try {
        await host.type(busy);
        await until("the agent to be in a turn", () => (requests(busy) > 0 ? true : undefined), 120_000, log);
      } catch (error) {
        release();
        throw error;
      }
      return release;
    },
    clear: async (goesOn) => {
      // Codex takes no /new in a running turn, so the person ends the turn first. The plugin stands still for that time, or it would hand the message to the old conversation.
      const standing = host.pluginProcesses().map(({ pid }) => pid);
      const goOn = async (): Promise<void> => {
        for (const pid of standing) if (inspect(pid)?.state === "T") signal(pid, "SIGCONT");
      };
      const clearedAt = Date.now();
      let session: string;
      try {
        for (const pid of standing) await freeze(pid);
        await host.interrupt();
        goesOn();
        await host.emptyComposer();
        session = await host.newSession(false, goOn);
      } finally {
        await goOn();
      }
      const answeredAfterMs = Date.now() - clearedAt;
      return { session, clearedAt, registeredAt: await registers(), answeredAfterMs };
    },
    tellsNoTurn: true,
    startsWithAWord: true,
    resumeLeft: async () => {
      host.thread = first;
      await host.resume(false);
    },
    oldMayTakeIt: false,
    rows: async (session) => shownRows(host.allRollouts().filter(({ thread }) => thread === threadOf(session)), "").map(({ text }) => text),
    records: async (session) => (session === host.id ? host.records() : []),
    recordsFile: () => (podSession === undefined ? undefined : host.recordsPath),
    requests,
    log,
    capture: (label) => host.capture(label),
  };
}

export const codexGapsOnNative = (scenarios: CodexScenarios, dir: string): Promise<void> => gapsOnNative(codexNative(scenarios, dir), () => codexNative(scenarios, join(dir, "another-new-session")));
export const codexLosesItsRecord = (scenarios: CodexScenarios, dir: string): Promise<void> => {
  const givenByThePod = Bun.randomUUIDv7();
  const before = codexNative(scenarios, dir, givenByThePod);
  return losesItsRecord(before, () => codexNative(scenarios, join(dir, "new-pod"), givenByThePod, before.host));
};
const LIST_LOST = /follows no topic any more/gi;
/**
 * A pod with a new id resumes the thread of an earlier pod. The record of the new id is empty and Envoy never had a list for it, but the conversation is
 * no new one, so the agent reads once that its list was lost. At the thread's own first start it reads nothing of that.
 */
export const codexResumesUnknownToEnvoy = async (scenarios: CodexScenarios, dir: string): Promise<void> => {
  const session = codexNative(scenarios, dir, Bun.randomUUIDv7());
  const { host, relay } = session;
  const saysListLost = async (): Promise<number> => (await told(session, session.id())).reduce((count, line) => count + [...line.matchAll(LIST_LOST)].length, 0);
  await session.begin();
  const first = session.id();
  const thread = host.thread;
  await arrives(session, marker("handled-under-the-first-id"));
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  const atTheFirstStart = await saysListLost();
  await session.capture("under-the-first-id");
  await session.stopInOrder();
  const second = Bun.randomUUIDv7();
  Object.assign(host, { podSession: second });
  if (session.id() !== second || (await session.records(second)).length > 0) throw new Refusal("The second id has a record already");
  const listBefore = (await (await storesOf(session, second)).list()) ?? null;
  if (listBefore !== null) throw new Refusal(`Envoy has a list for the second id already: ${listBefore}`);
  await registersForThePodOf(scenarios.rig.realServices!, { dir: host.dir, id: host.machine }, second);
  await session.resume();
  const words = marker("under-the-second-id");
  await relay.publish(second, words);
  await asks(session);
  const shownAfterMs = await shows(session, words, MAIL_MS).catch(() => null);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  const inAll = await saysListLost();
  await session.capture("final-native");
  const signs = (await session.records(second)).flatMap(({ kind, payload }) => (kind === "native-session" && "knewList" in payload ? [payload] : []));
  const found = { first, second, isTheSameThread: host.thread === thread, atTheFirstStart, inAll, isLineRead: session.requests("follows no topic any more") > 0, shownAfterMs, signs, lines: (await told(session, second)).map((line) => line.slice(0, 500)) };
  judged(session, "resumed-unknown.jsonl", "native-resumed-unknown", found);
  if (!found.isTheSameThread) throw new Refusal("Codex opened another thread");
  assert(shownAfterMs !== null, "The resumed thread gets no mail under its new id");
  assert.equal(atTheFirstStart, 0, "A session that starts for the first time reads that its list was lost");
  assert.deepEqual([inAll, found.isLineRead], [1, true], `The agent of a resumed thread without a record reads ${inAll} times that its list was lost`);
};
export const codexEndsWithUnreadMail = (scenarios: CodexScenarios, dir: string): Promise<void> => endsUnreadOnNative(codexNative(scenarios, dir));
export const codexOriginOnNative = (scenarios: CodexScenarios, dir: string): Promise<void> => originOnNative(codexNative(scenarios, dir));
export const codexMovesThereAndBack = (scenarios: CodexScenarios, dir: string): Promise<void> => movesThereAndBack(codexNative(scenarios, dir));
export const codexMovesThreeTimes = (scenarios: CodexScenarios, dir: string): Promise<void> => movesThereAndBack(codexNative(scenarios, dir), true);
export const codexWritesToARole = (scenarios: CodexScenarios, dir: string): Promise<void> => writesToARoleOnTheRelay(codexNative(scenarios, dir), codexNative(scenarios, join(dir, "partner")));
export const codexLosesAProject = (scenarios: CodexScenarios, dir: string): Promise<void> => losesAProject(codexNative(scenarios, dir));
export const codexQuietCards = (scenarios: CodexScenarios, dir: string, then: "goes-on" | "dies" | "clears"): Promise<void> => quietCardsOnNative(codexNative(scenarios, dir), then);
export const codexStopsOnNative = (scenarios: CodexScenarios, dir: string, asideFirst: boolean): Promise<void> => stopsOnNative(codexNative(scenarios, dir), { movesBack: false, sendsAgain: true, asideFirst });
