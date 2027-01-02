import { strict as assert } from "node:assert";
import { randomUUID } from "node:crypto";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { endsUnreadOnNative, gapsOnNative, type NativeSession, originOnNative } from "./host-records-native-checks";
import { quietCardsOnNative } from "./host-records-native-quiet";
import { goesBackOnTheRelay } from "./host-records-native-back-on-the-relay";
import { clearsAfterASecondProgram, clearsTwice, deletesOnNative, goesBackToTheLeft, type WayBack } from "./host-records-native-death";
import { losesMailboxes, neverSeesAProject } from "./host-records-native-loss";
import { losesItsRecord } from "./host-records-native-lost-record";
import { type Compaction, keepsItsOrderAtACompaction } from "./host-records-native-compaction-order";
import { keepsItsOrderAtASilentDispatch } from "./host-records-native-silent-dispatch";
import { openDispatchGate } from "./host-records-dispatch-gate";
import { keepsItsOrderAtARefusal, type SaveRefusal } from "./host-records-native-refusal";
import { keepsItsOrder } from "./host-records-native-server-stops";
import { clearsInPlace, printsWithUnreadMail, wakesOnce } from "./host-records-native-wake";
import { savedOnTheRelay } from "./host-records-native-saved";
import { losesAProject, movesThereAndBack, stopsOnNative, writesToARoleOnTheRelay } from "./host-records-native-moves";
import type { PiHost } from "./host-records-pi-host";
import { clearsAndRegisters, marker, registersForThePodOf, servicesOf } from "./host-records-pi-real-native";
import { piEntries, piRecords } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { cleanEnvironment, type Json, jsonl, present, Process, Refusal, text, until } from "./host-records-runtime";

const ENDS_MS = 60_000;
/** The stand-in model can hold a turn for a whole move, and Oh My Pi must not give it up. */
const UNHURRIED = { PI_STREAM_IDLE_TIMEOUT_MS: "0", PI_STREAM_FIRST_EVENT_TIMEOUT_MS: "0" };
const TURN_MS = 180_000;

/** Ends the program as a person's machine does, so that it can save and sign off, and then clears what the case started beside it. */
async function stopsInOrder(host: PiHost, log: () => string): Promise<Json> {
  const launches = readdirSync(host.dir).filter((name) => /^launch-\d+$/.test(name)).map((name) => Number(name.slice(7)));
  const file = join(host.dir, `launch-${Math.max(...launches)}`, "stdout.log");
  const said = (): readonly Json[] => jsonl(readFileSync(file, "utf8"));
  const { pid } = await host.state();
  if (typeof pid !== "number" || said().find((row) => row.ready === true)?.pid !== pid) throw new Refusal(`The program's process is not known: ${pid} and ${file}`);
  const from = Date.now();
  try {
    process.kill(pid, "SIGTERM");
    const end = await until("the program to end by itself", () => said().find((row) => "exited" in row), ENDS_MS, log).catch((error: unknown) => {
      throw new Refusal(`The program did not end at SIGTERM: ${String(error).slice(0, 600)}`);
    });
    const ended = { ms: Date.now() - from, exited: end.exited, signal: end.signal };
    console.log(`native-stop-in-order ${JSON.stringify(ended)}`);
    // Oh My Pi answers the signal with its own end, by the exit code of a program that ended at a SIGTERM.
    if (typeof end.signal === "string" || ![0, 143].includes(end.exited)) throw new Refusal(`The signal ended the program before it could stop in order: ${JSON.stringify(ended)}`);
    return ended;
  } finally {
    await host.kill();
  }
}

/** Oh My Pi's program behind its RPC, with its journal in a file. */
function piNative(scenarios: PiScenarios, dir: string, environment?: Readonly<Record<string, string>>, tools?: readonly string[], storage?: "sql"): NativeSession & { readonly host: PiHost; readonly goesOnIn: (session: string) => Promise<number> } {
  servicesOf(scenarios);
  const { rig, relay, model, door } = scenarios;
  const host = scenarios.pi(dir, environment === undefined ? undefined : { environment, ...(tools === undefined ? {} : { tools }), ...(storage === undefined ? {} : { storage }) });
  let now = host.id;
  const earlier: string[] = [];
  const paths = new Map<string, string>();
  const conversation = async (): Promise<string> => {
    const { session, transcript } = await host.state();
    assert(typeof session === "string" && typeof transcript === "string", "The program does not name its conversation");
    paths.set(session, transcript);
    return session;
  };
  const log = (): string => host.programLog().slice(-3_000);
  const journalOf = (session: string): Promise<string> => (session === host.id ? host.journal() : host.journal(session).catch(() => ""));
  const prompt = async (words: string): Promise<void> => {
    await host.prompt(words);
    await until(
      `the turn of ${words} to end`,
      async () => {
        if (door.requests(words).length === 0) return undefined;
        const { streaming, settled, queued } = await host.state();
        return streaming === false && settled === true && queued === 0 ? true : undefined;
      },
      TURN_MS,
      log
    );
  };
  return {
    host,
    goesOnIn: async (session) => {
      earlier.push(now, session);
      now = session;
      return registersForThePodOf(rig.realServices!, host, session);
    },
    rig,
    relay,
    dir: host.dir,
    id: () => now,
    begin: async () => {
      await host.start(false, undefined, false);
      await prompt(marker("begins"));
    },
    resume: () => host.start(true, undefined, false),
    prompt,
    kill: () => host.kill(),
    onRelay: (isOnRelay) => {
      const { ENVOY_NATIVE_NATS_URL: _named, ...kept } = host.environment;
      host.environment = isOnRelay ? ({ ...kept, ENVOY_NATIVE_NATS_URL: undefined } as unknown as Record<string, string>) : kept;
    },
    stopInOrder: () => stopsInOrder(host, log),
    secondProgram: async () => {
      const settings = join(host.root, "agent", "envoy.json");
      const ofTheFirst = readFileSync(settings, "utf8");
      const second = new Process([process.execPath, join(rig.root, host.agentFile)], join(host.dir, "second-program"), cleanEnvironment({ HOST_RECORDS_LAUNCH_JSON: JSON.stringify({ ...host.launch(true), session: now }), HOST_RECORDS_RUN: host.run }));
      const end = async (): Promise<void> => {
        if (second.child.exitCode === null && second.child.signalCode === null) second.child.kill("SIGTERM");
        await Promise.race([second.exited, Bun.sleep(ENDS_MS)]);
      };
      try {
        const ready = await until("the second program to be ready", () => {
          if (second.child.exitCode !== null || second.child.signalCode !== null) throw new Refusal(`The second program ended before it was ready: ${JSON.stringify(second.observed()).slice(0, 1_500)}`);
          return second.rows.find((row) => row.ready === true);
        }, 120_000);
        const state = (await (await fetch(`http://127.0.0.1:${ready.port}/state`, { headers: { "x-host-records-run": host.run }, signal: AbortSignal.timeout(30_000) })).json()) as Json;
        if (state.session !== now) throw new Refusal(`The second program opened another conversation: ${JSON.stringify(state).slice(0, 600)}`);
        return async () => {
          const from = Date.now();
          process.kill(Number(ready.pid), "SIGTERM");
          const exit = await until("the second program to end by itself", () => second.rows.find((row) => "exited" in row), ENDS_MS).catch((error: unknown) => {
            throw new Refusal(`The second program did not end at SIGTERM: ${String(error).slice(0, 600)}`);
          });
          await end();
          writeFileSync(settings, ofTheFirst, { mode: 0o600 });
          return { ms: Date.now() - from, exited: exit.exited ?? null, signal: exit.signal ?? null };
        };
      } catch (error) {
        await end();
        throw error;
      }
    },
    heldTurn: async () => {
      const busy = marker("holds-the-turn");
      model.hold(busy);
      const release = (): void => model.release(busy);
      try {
        await host.prompt(busy);
        await until("the agent to be in a turn", () => (door.requests(busy).length > 0 ? true : undefined), 120_000, log);
      } catch (error) {
        release();
        throw error;
      }
      return release;
    },
    clear: async () => {
      const { session, clearedAt, registered, answered } = await clearsAndRegisters(scenarios, host, [...earlier, now], 0);
      earlier.push(now, session);
      now = session;
      return { session, clearedAt, registeredAt: await registered, answeredAfterMs: await answered };
    },
    saveLog: () => writeFileSync(join(host.dir, "program-log.txt"), host.programLog(), { mode: 0o600 }),
    clearTwice: async () => {
      const from = Date.now();
      const first = await clearsAndRegisters(scenarios, host, [...earlier, now], 0);
      // The session between lives for a moment alone, so nobody waits for its sign-in.
      const endOf = (promise: Promise<number>): Promise<unknown> => promise.then((ms) => ms, (error: unknown) => String(error).slice(0, 300));
      const between = Promise.all([endOf(first.registered), endOf(first.answered)]);
      const secondAfterMs = Date.now() - from;
      const second = await clearsAndRegisters(scenarios, host, [...earlier, now, first.session], 0);
      earlier.push(now, first.session, second.session);
      now = second.session;
      const answeredAfterMs = await second.answered;
      return { between: first.session, secondAfterMs, registeredAt: await second.registered, answeredAfterMs, ofTheOneBetween: await Promise.race([between, Bun.sleep(30_000).then(() => "open")]) };
    },
    switches: {
      goesTo: async (command) => {
        const left = await conversation();
        const [word, id] = command.split(" ");
        const sessionPath = id === undefined ? undefined : paths.get(id);
        if (word === "/resume" && sessionPath === undefined) throw new Refusal(`The program was never in the conversation ${id}`);
        assert.notEqual((await host.omp(word === "/clear" ? { type: "new_session" } : { type: "switch_session", sessionPath })).cancelled, true, `The program did not do ${command}`);
        const session = await conversation();
        if (session === left) throw new Refusal(`The program stayed in its conversation at ${command}`);
        if (!earlier.includes(left)) earlier.push(left);
        now = session;
        return { session, source: word === "/clear" ? "clear" : "resume" };
      },
      isNoted: () => undefined,
      registers: (session) => registersForThePodOf(rig.realServices!, host, session),
      opensAnew: async (session) => {
        if (session !== host.id && !paths.has(session)) throw new Refusal("No program ran in that conversation before");
        host.opens = session;
        now = session;
        await host.start(true, undefined, false);
        const opened = await conversation();
        if (opened !== session) throw new Refusal(`The new program opened another conversation: ${opened}`);
      },
    },
    resumeLeft: async () => {
      now = host.id;
      host.opens = undefined;
      await host.start(true, undefined, false);
    },
    held: async () => (await host.state()).queued,
    isInATurn: async () => (await host.state()).streaming === true,
    oldMayTakeIt: false,
    rows: async (session) =>
      piEntries(await journalOf(session))
        .filter(({ type, message }) => type === "custom_message" || (type === "message" && message?.role === "user"))
        .map(({ content, message }) => text(content ?? message?.content ?? "")),
    records: async (session) => piRecords(await journalOf(session)),
    requests: (words) => door.requests(words).length,
    command: { marks: [randomUUID(), randomUUID(), randomUUID()], text: (mark) => door.command(mark), ran: (mark) => door.ran(mark) },
    log,
    capture: async (label) => {
      await host.capture(label);
      if (now !== host.id) writeFileSync(join(host.dir, "new-conversation-journal.jsonl"), await host.journal(now), { mode: 0o600 });
    },
  };
}

/** The program's own log says why it ended, also where it can no longer be asked. */
async function savesItsLog(session: NativeSession, run: (session: NativeSession) => Promise<void>): Promise<void> {
  try {
    await run(session);
  } finally {
    session.saveLog?.();
  }
}

export const piClearsAfterASecondProgram = (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), clearsAfterASecondProgram);
export const piGoesBackOnTheRelay = (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), goesBackOnTheRelay);
export const piGoesBackToTheLeft = (how: WayBack, isAnswered = false) => (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), (session) => goesBackToTheLeft(session, how, isAnswered));
export const piLosesItsRecord = (scenarios: PiScenarios, dir: string): Promise<void> => {
  const session = piNative(scenarios, dir);
  if (session.host.storage !== "file") throw new Refusal("Oh My Pi keeps its records in the database, so an empty disk loses none");
  return losesItsRecord(session, () => {
    session.host.emptyRoot();
    return session;
  });
};
export const piGapsOnNative = (scenarios: PiScenarios, dir: string): Promise<void> => gapsOnNative(piNative(scenarios, dir), () => piNative(scenarios, join(dir, "another-new-session")));
export const piEndsWithUnreadMail = (scenarios: PiScenarios, dir: string): Promise<void> => endsUnreadOnNative(piNative(scenarios, dir));
export const piOriginOnNative = (scenarios: PiScenarios, dir: string): Promise<void> => originOnNative(piNative(scenarios, dir));
export const piMovesThereAndBack = (scenarios: PiScenarios, dir: string): Promise<void> => movesThereAndBack(piNative(scenarios, dir, UNHURRIED));
export const piMovesThreeTimes = (scenarios: PiScenarios, dir: string): Promise<void> => movesThereAndBack(piNative(scenarios, dir, UNHURRIED), true);
export const piWritesToARole = (scenarios: PiScenarios, dir: string): Promise<void> => writesToARoleOnTheRelay(piNative(scenarios, dir, UNHURRIED, ["envoy_publish"]), piNative(scenarios, join(dir, "partner"), UNHURRIED));
export const piLosesAProject = (scenarios: PiScenarios, dir: string): Promise<void> => losesAProject(piNative(scenarios, dir, UNHURRIED));
export const piStopsOnNative = (movesBack: boolean, sendsAgain: boolean, isOnTheRelay = false, asideFirst = false) => (scenarios: PiScenarios, dir: string): Promise<void> => stopsOnNative(piNative(scenarios, dir, UNHURRIED), { movesBack, sendsAgain, isOnTheRelay, asideFirst });
export const piQuietCards = (then: "goes-on" | "dies" | "clears") => (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), (session) => quietCardsOnNative(session, then));
export const piWorksAtTheStoreLoss = (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), (session) => losesMailboxes(session, "works"));
export const piIsStoppedAtTheStoreLoss = (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), (session) => losesMailboxes(session, "is stopped"));
export const piNeverSeesAProject = (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), neverSeesAProject);
export const piKeepsItsOrderAtASilentDispatch = (path: "native" | "relay") => async (scenarios: PiScenarios, dir: string): Promise<void> => {
  const gate = await openDispatchGate(scenarios.rig, scenarios.selection.placement, dir);
  const session = piNative(scenarios, dir, UNHURRIED);
  session.host.reachDispatchBy(gate);
  const other = piNative(scenarios, join(dir, "another-session"), UNHURRIED);
  await savesItsLog(session, (opened) =>
    keepsItsOrderAtASilentDispatch(opened, other, path, {
      isSilent: () => gate.become(process.env.HOST_RECORDS_DISPATCH_OUTAGE === "refused" ? "unavailable" : "silent"),
      speaks: () => gate.become("open"),
      askedFor: (message) => gate.acceptReads.filter((read) => read.message === message).map(({ at }) => at),
      read: (words) => scenarios.door.requests(words).map((request) => JSON.stringify(request.input.messages)),
    })
  );
};
/** Well over the limit together with what the program itself always sends, and well under it without. */
const COMPACTS_AT_TOKENS = 40_000;
const FILLS_THE_CONVERSATION = "An earlier turn says this. ".repeat(9_000);
const COMPACTS_BY_ITSELF = `compaction:\n  methodOrder:\n    - soft\n  keepRecentTokens: 1\n  thresholdTokens: ${COMPACTS_AT_TOKENS}\n`;
const SUMMARY_REQUEST = "<conversation>";
export const piKeepsItsOrderAtACompaction = (path: "native" | "relay") => (scenarios: PiScenarios, dir: string): Promise<void> => {
  const opened = piNative(scenarios, dir, UNHURRIED);
  const { host } = opened;
  const { door, model } = scenarios;
  host.files["agent/config.yml"] = COMPACTS_BY_ITSELF;
  const asksForASummary = (request: Json): boolean => text(request.input.messages.findLast((message: Json) => message.role === "user")?.content).includes(SUMMARY_REQUEST);
  const begins = async (round: string): Promise<Compaction> => {
    const words = marker(`too-long-${round}`);
    model.hold(words);
    try {
      await host.prompt(`${words} ${FILLS_THE_CONVERSATION}`);
      await until("the agent to be in the long turn", () => (door.requests(words).length > 0 ? true : undefined), TURN_MS);
      // The turn goes on, and the summary that the program asks for at its end is held in its place.
      model.release(words);
      model.hold(words);
      await until("the program to ask for a summary", () => (door.requests(words).some(asksForASummary) ? true : undefined), ENDS_MS);
    } catch (error) {
      model.release(words);
      throw new Refusal(`No compaction began by itself: ${String(error).slice(0, 600)}`);
    }
    return { goesOn: () => model.release(words) };
  };
  return savesItsLog(opened, (session) =>
    keepsItsOrderAtACompaction(session, path, {
      begins,
      ended: async () => piEntries(await host.journal()).filter((entry) => entry.type === "compaction").map((entry) => Date.parse(entry.timestamp)),
      handedOver: async (words) => {
        let newest = 0;
        return piEntries(await host.journal()).flatMap((entry) => {
          // The time of an entry is that of its hand-over. It enters the conversation no sooner than the newest entry before it.
          newest = Math.max(newest, Date.parse(entry.timestamp) || 0);
          const found = entry.type === "custom_message" ? [...new Set(JSON.stringify(entry.content).match(words) ?? [])] : [];
          return found.map((each) => ({ words: each, at: Date.parse(entry.timestamp), entered: newest, as: String(entry.details?.handOver ?? "none") }));
        });
      },
      read: (words) => door.requests(words).filter((request) => !asksForASummary(request)).map((request) => JSON.stringify(request.input.messages)),
      rests: async () => {
        const { streaming, settled, queued } = await host.state();
        return streaming === false && settled === true && queued === 0;
      },
    })
  );
};
export const piKeepsItsOrder = (path: "native" | "relay", store: "mailboxes" | "log") => (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), (session) => keepsItsOrder(session, path, store));
/** PostgreSQL refuses each write into the session's own conversation that brings the words, until the answer's `end`. */
async function refusesASave(host: PiHost, words: string): Promise<SaveRefusal> {
  const quoted = (value: string): string => `'${value.replaceAll("'", "''")}'`;
  const name = `host_records_refusal_${randomUUID().replaceAll("-", "").slice(0, 12)}`;
  const tries = `public.${name}_tries`;
  const path = await host.sqlTranscriptPath();
  const each = (table: string): string => `create trigger ${name} before insert or update on public.${table} for each row execute function public.${name}()`;
  await host.sql(
    `create sequence ${tries}; create function public.${name}() returns trigger language plpgsql as $$ begin if new.path = ${quoted(path)} and position(${quoted(words)} in new.content) > 0 then perform nextval('${tries}'); raise exception 'host-records refuses this save for a while'; end if; return new; end $$; ${each("omp_session_files")}; ${each("omp_session_files_parts")}`
  );
  return {
    // A sequence keeps its count when the transaction that moved it is refused.
    tries: async () => Number((await host.sql(`select json_build_object('tries', case when is_called then last_value else 0 end) from ${tries}`))[0]?.tries ?? 0),
    end: async () => void (await host.sql(`drop function public.${name}() cascade; drop sequence ${tries}`)),
  };
}
export const piKeepsItsOrderAtARefusal = (path: "native" | "relay") => (scenarios: PiScenarios, dir: string): Promise<void> => {
  const refusing = piNative(scenarios, dir, UNHURRIED, undefined, "sql");
  const other = piNative(scenarios, join(dir, "another-session"), UNHURRIED);
  const firstRead = (words: string): string | undefined => {
    const [request] = scenarios.door.requests(words);
    return request === undefined ? undefined : JSON.stringify(request.input.messages);
  };
  return savesItsLog(refusing, (session) => keepsItsOrderAtARefusal(session, other, path, (words) => refusesASave(refusing.host, words), firstRead));
};
export const piClearsTwice = (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), clearsTwice);
export const piWakesOnce = (onRelay: boolean) => (scenarios: PiScenarios, dir: string): Promise<void> => wakesOnce(piNative(scenarios, dir, UNHURRIED), { hold: (words) => void scenarios.model.hold(words), release: (words) => void scenarios.model.release(words) }, onRelay);

const PRINTS_MS = 180_000;
const SLOW_START = "scripts/e2e/lib/host-records-pi-slow-start-extension.ts";

/** One `omp --print` run that resumes the host's conversation, beside an extension that makes its start long. */
async function prints(host: PiHost, words: string, slowMs: number): Promise<Json> {
  const launch = host.launch(true);
  const environment = { ...(launch.environment as Readonly<Record<string, string>>), HOST_RECORDS_SLOW_START_MS: String(slowMs) };
  const agent = new Process(
    [process.execPath, join(host.rig.root, host.agentFile)],
    join(host.dir, "print-run"),
    cleanEnvironment({ HOST_RECORDS_LAUNCH_JSON: JSON.stringify({ ...launch, environment, print: words, extensionsAfter: [join(host.rig.root, SLOW_START)] }), HOST_RECORDS_RUN: host.run })
  );
  const ended = await Promise.race([agent.exited.then(() => true), Bun.sleep(PRINTS_MS).then(() => false)]);
  if (!ended) {
    process.kill(-agent.child.pid!, "SIGKILL");
    await agent.exited;
  }
  const ran = agent.rows.find((row) => row.printed === true);
  if (ended && ran === undefined) throw new Refusal(`The print run told nothing: ${JSON.stringify(agent.observed()).slice(0, 900)}`);
  const said: Json = { ...(ran ?? { exited: null, out: "", err: "" }), steps: jsonl(present(join(host.root, "proof", "slow-start.jsonl"))) };
  writeFileSync(join(host.dir, "print-run.json"), JSON.stringify(said), { mode: 0o600 });
  return { ...said, out: String(said.out).slice(-600), err: String(said.err).slice(-1_200) };
}

export const piPrintsWithUnreadMail = (scenarios: PiScenarios, dir: string): Promise<void> => {
  const session = piNative(scenarios, dir, UNHURRIED);
  return savesItsLog(session, (opened) => printsWithUnreadMail(opened, (words, slowMs) => prints(session.host, words, slowMs)));
};

const RESETS = /"type":"reset_boundary"/g;

export const piClearsInPlace = (scenarios: PiScenarios, dir: string): Promise<void> => {
  const session = piNative(scenarios, dir, UNHURRIED);
  const { host } = session;
  const resets = async (): Promise<number> => [...(await host.journal()).matchAll(RESETS)].length;
  const clears = async (): Promise<Json> => {
    const before = await resets();
    await host.types("/clear");
    await Bun.sleep(2_000);
    for (let presses = 1; presses <= 3; presses += 1) {
      await host.types("\r");
      const isCleared = await until("the conversation to have the line of a /clear", async () => ((await resets()) > before ? true : undefined), 15_000).catch(() => false);
      if (isCleared === true) return { presses, resets: (await resets()) - before };
    }
    throw new Refusal(`The terminal ran no /clear: ${String((await host.state()).screen).slice(-1_500)}`);
  };
  return savesItsLog(session, (opened) =>
    clearsInPlace(
      opened,
      {
        refuses: (isRefusing) => void (scenarios.model.refusal = isRefusing ? 400 : undefined),
        sees: (words) => scenarios.model.requests.filter(({ input }) => JSON.stringify(input.messages).includes(words)).length,
      },
      {
        starts: async () => {
          host.inATerminal = true;
          await host.start(true, undefined, false).catch((error: unknown) => {
            throw new Refusal(`Oh My Pi does not start in a terminal: ${String(error).slice(0, 1_500)}`);
          });
        },
        clears,
        isOver: () => void (host.inATerminal = false),
      }
    )
  );
};

const NAMES_ITS_SESSION = /no registration for this pod's session ([0-9a-f-]{36}) yet/g;

export const piDeletes = (scenarios: PiScenarios, dir: string): Promise<void> => {
  const session = piNative(scenarios, dir, UNHURRIED);
  const { host } = session;
  const { model, door } = scenarios;
  const screen = async (): Promise<string> => String((await host.state().catch(() => ({ screen: "" }))).screen ?? "").slice(-1_500);
  return savesItsLog(session, (opened) =>
    deletesOnNative(opened, {
      starts: async () => {
        host.inATerminal = true;
        await host.start(true, undefined, false).catch((error: unknown) => {
          throw new Refusal(`Oh My Pi does not start in a terminal: ${String(error).slice(0, 1_500)}`);
        });
      },
      heldTurn: async () => {
        const busy = marker("holds-the-turn");
        model.hold(busy);
        const release = (): void => model.release(busy);
        try {
          await host.types(busy);
          await Bun.sleep(2_000);
          await host.types("\r");
          await until("the agent in the terminal to be in a turn", () => (door.requests(busy).length > 0 ? true : undefined), 120_000, () => host.programLog().slice(-3_000));
        } catch (error) {
          release();
          throw new Refusal(`The terminal began no turn: ${String(error).slice(0, 900)} ${await screen()}`);
        }
        return release;
      },
      deletes: async () => {
        const named = async (): Promise<readonly string[]> => [...(await host.file("stderr")).matchAll(NAMES_ITS_SESSION)].map(([, id]) => id!);
        const known = [host.id, ...(await named())];
        const screens: string[] = [];
        await host.types("/delete");
        await Bun.sleep(2_000);
        screens.push(await screen());
        for (let presses = 1; presses <= 4; presses += 1) {
          await host.types("\r");
          const next = await until("the program to name its next session", async () => (await named()).find((id) => !known.includes(id)), 15_000).catch(() => undefined);
          screens.push(await screen());
          if (next !== undefined) return { presses, screens, registeredAt: await session.goesOnIn(next) };
        }
        throw new Refusal(`The terminal opened no other conversation at the /delete: ${JSON.stringify(screens)}`);
      },
      isGone: async (old) => (await host.journal(old).catch((error: unknown) => (/holds 0 journals/.test(String(error)) ? "" : Promise.reject(error as Error)))) === "",
      requestsWithBoth: (one, other) => (model.requests as readonly Json[]).filter((request) => [one, other].every((words) => JSON.stringify(request.input ?? request).includes(words))).length,
      saves: async (last) => writeFileSync(join(host.dir, "next-conversation-journal.jsonl"), await host.journal(last), { mode: 0o600 }),
    })
  );
};
export const piSavedOnTheRelay = (then: "stop" | "goes-on") => (scenarios: PiScenarios, dir: string): Promise<void> => savesItsLog(piNative(scenarios, dir, UNHURRIED), (session) => savedOnTheRelay(session, then));
