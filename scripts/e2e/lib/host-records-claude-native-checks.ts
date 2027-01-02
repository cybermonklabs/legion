import { randomUUID } from "node:crypto";
import { accessSync, chmodSync, constants, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { reportsItsSessions, serversOf, sessionEndsOf, sessionNamedAtTheClear, sessionStartsOf } from "./host-records-claude-early-end";
import { PLUGIN_DIR_DATA } from "./host-records-claude-sessions";
import { claudeProcess } from "./host-records-claude-stop";
import { inspect } from "./host-records-codex-process";
import type { Host } from "./host-records-host";
import { goesBackOnTheRelay } from "./host-records-native-back-on-the-relay";
import { followsWhileStopped, keepsCards } from "./host-records-native-kept";
import { clearsAfterASecondProgram, diesInTheClear, goesBackToTheLeft, type WayBack } from "./host-records-native-death";
import { arrives, asks, endsUnreadOnNative, gapsOnNative, inTheMailbox, judged, type NativeSession, originOnNative, rowsWith, storesOf } from "./host-records-native-checks";
import { commandsAroundAClear, commandsOnTheRelay, commandsUnderAnotherId } from "./host-records-native-commands";
import { quietCardsOnNative } from "./host-records-native-quiet";
import { tellsHowManyWait } from "./host-records-native-held";
import { losesMailboxes, neverSeesAProject } from "./host-records-native-loss";
import { losesItsRecord } from "./host-records-native-lost-record";
import { savedOnTheRelay } from "./host-records-native-saved";
import { losesAProject, movesThereAndBack, stopsBesideAQuestion, stopsOnNative } from "./host-records-native-moves";
import { marker, registersForThePodOf, servicesOf } from "./host-records-pi-real-native";
import { heldNotes, type Json, hostRecords, jsonl, matching, Refusal, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const ENDS_MS = 60_000;
/** How long the terminal gets to take the typed `/clear` before the turn goes on. */
const TAKES_IT_MS = 2_000;

/** Ends Claude Code itself by SIGTERM, and then clears what the case started beside it. Claude Code's own hook says that it ended in order. */
async function stopsInOrder(host: Host, binary: string, hook = host.dir): Promise<Json> {
  const pid = claudeProcess(host.run, binary);
  const before = sessionEndsOf(hook).length;
  const from = Date.now();
  try {
    process.kill(pid, "SIGTERM");
    await until("Claude Code to end by itself", () => ([undefined, "Z"].includes(inspect(pid)?.state) ? true : undefined), ENDS_MS).catch((error: unknown) => {
      throw new Refusal(`Claude Code did not end at SIGTERM: ${String(error).slice(0, 600)}`);
    });
    await until("the plugin's server to end by itself", () => (serversOf(host).length === 0 ? true : undefined), ENDS_MS).catch((error: unknown) => {
      throw new Refusal(`The plugin's server outlives Claude Code: ${String(error).slice(0, 600)}`);
    });
    const ended = { ms: Date.now() - from, ends: sessionEndsOf(hook).slice(before) };
    console.log(`native-stop-in-order ${JSON.stringify(ended)}`);
    if (ended.ends.length === 0) throw new Refusal("Claude Code told its own hook of no end of the session, so it did not stop in order");
    return ended;
  } finally {
    await host.kill();
  }
}

/** Claude Code in a terminal, since one under Legion's bridge never takes the native path. */
function claudeNative(scenarios: Scenarios, dir: string, environment: Readonly<Record<string, string>> = {}): NativeSession {
  servicesOf(scenarios);
  const { rig, relay, model } = scenarios;
  const host = scenarios.host(dir, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, host.dir);
  // The stand-in model can hold a turn for a whole move.
  host.environment = { ...host.environment, API_TIMEOUT_MS: "3600000", ...environment };
  let now = host;
  // The program that the terminal runs. It is another one once all of Claude Code has died and the new conversation is resumed.
  let program = host;
  const clears: Host[] = [];
  const requests = (words: string): number => model.requests.filter(({ input }) => JSON.stringify(input.messages).includes(words)).length;
  const of = (session: string): Host => (session === host.id ? host : (clears.find(({ id }) => id === session) ?? clears.at(-1) ?? now));
  const transcriptOf = (session: string): Promise<string> => (session === host.id ? host.stored("transcript") : of(session).stored("transcript").catch(() => ""));
  const prompt = async (words: string): Promise<void> => {
    const before = jsonl(await transcriptOf(now.id)).length;
    await program.prompt(words);
    await until(
      `the turn of ${words} to end`,
      async () => {
        const rows = jsonl(await transcriptOf(now.id)).slice(before);
        const from = rows.findIndex((row) => row.type !== "queue-operation" && JSON.stringify(row).includes(words));
        return from >= 0 && rows.slice(from).some((row) => row.subtype === "turn_duration") ? true : undefined;
      },
      120_000
    );
  };
  const goesBy = async (what: string, by: () => Promise<void>): Promise<{ readonly session: string; readonly source: string }> => {
    const known = sessionStartsOf(host.dir).length;
    await by();
    const start = await until(`Claude Code to run ${what}`, () => sessionStartsOf(host.dir)[known], 60_000).catch((error: unknown) => {
      throw new Refusal(`Claude Code opened no conversation at ${what}: ${String(error).slice(0, 600)}`);
    });
    const session = String(start.session_id);
    const open = session === host.id ? host : clears.find(({ id }) => id === session);
    if (open === undefined) {
      const opened = scenarios.host(join(host.dir, clears.length === 0 ? "after-clear" : `after-clear-${clears.length + 1}`), true, session, undefined, host.root);
      opened.pluginData = host.pluginData;
      clears.push(opened);
    }
    now = of(session);
    return { session, source: String(start.source) };
  };
  const marks = [randomUUID(), randomUUID(), randomUUID()] as const;
  for (const mark of marks)
    host.files[`config/commands/hr-native-${mark}.md`] = `---\ndescription: A command of the origin proof.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`;
  return {
    rig,
    relay,
    dir: host.dir,
    id: () => now.id,
    begin: async () => {
      await host.start(false, undefined, false);
      await prompt("HOST-RECORDS-START-1");
    },
    resume: () => host.start(true, undefined, false),
    losesItsDisk: () => host.emptyRoot(),
    prompt,
    kill: () => program.kill(),
    onRelay: (isOnRelay) => {
      const { ENVOY_NATIVE_NATS_URL: _named, ...kept } = host.environment;
      host.environment = isOnRelay ? ({ ...kept, ENVOY_NATIVE_NATS_URL: undefined } as unknown as Record<string, string>) : kept;
    },
    stopInOrder: () => stopsInOrder(program, rig.claude, host.dir),
    secondProgram: async () => {
      const second = scenarios.host(join(host.dir, "second-program"), true, now.id, undefined, host.root);
      second.isBeside = true;
      second.pluginData = host.pluginData;
      second.isInThePodOf(host);
      second.environment = host.environment;
      await second.start(true, undefined, false);
      return () => stopsInOrder(second, rig.claude, host.dir);
    },
    heldTurn: async (more = "") => {
      const busy = marker("holds-the-turn");
      model.hold(busy);
      const release = (): void => model.release(busy);
      try {
        await program.prompt(`${busy}${more}`);
        await until("the agent to be in a turn", () => (requests(busy) > 0 ? true : undefined), 120_000);
      } catch (error) {
        release();
        throw error;
      }
      return release;
    },
    clear: async (goesOn) => {
      const clearedAt = Date.now();
      // The terminal takes the typed words in the running turn, and Claude Code runs them as the turn ends.
      const isOnTheScreen = async (): Promise<true | undefined> => (((await host.state()).screen ?? "").includes("/clear") ? true : undefined);
      await host.press("-l", "/clear");
      await until("the terminal to show the typed /clear", isOnTheScreen, 20_000);
      await host.press("Enter");
      await Bun.sleep(TAKES_IT_MS);
      await until("the terminal to hold the /clear behind the turn", isOnTheScreen, 20_000);
      goesOn();
      const session = await sessionNamedAtTheClear(host.dir, clears.map(({ id }) => id));
      const answeredAfterMs = Date.now() - clearedAt;
      const registeredAt = await registersForThePodOf(rig.realServices!, host, session);
      const cleared = scenarios.host(join(host.dir, clears.length === 0 ? "after-clear" : `after-clear-${clears.length + 1}`), true, session, undefined, host.root);
      cleared.pluginData = host.pluginData;
      clears.push(cleared);
      now = cleared;
      return { session, clearedAt, registeredAt, answeredAfterMs };
    },
    diesInTheClear: async (goesOn, how) => {
      const servers = serversOf(host).map(({ pid }) => pid);
      if (servers.length === 0) throw new Refusal("The session has no server of the plugin");
      const isOnTheScreen = async (): Promise<true | undefined> => (((await host.state()).screen ?? "").includes("/clear") ? true : undefined);
      await host.press("-l", "/clear");
      await until("the terminal to show the typed /clear", isOnTheScreen, 20_000);
      await host.press("Enter");
      await Bun.sleep(TAKES_IT_MS);
      await until("the terminal to hold the /clear behind the turn", isOnTheScreen, 20_000);
      // A server that stands still hears nothing of the new conversation, so it dies before it knows of it, however fast Claude Code is.
      for (const pid of servers) process.kill(pid, "SIGSTOP");
      const clearedAt = Date.now();
      goesOn();
      const session = await sessionNamedAtTheClear(host.dir, [host.id]);
      const namedAfterMs = Date.now() - clearedAt;
      for (const pid of servers) process.kill(pid, "SIGKILL");
      await until("the plugin's server to be gone", () => (servers.some((pid) => ![undefined, "Z"].includes(inspect(pid)?.state)) ? undefined : true), 20_000);
      const cleared = scenarios.host(join(host.dir, "after-clear"), true, session, undefined, host.root);
      cleared.pluginData = host.pluginData;
      clears.push(cleared);
      now = cleared;
      const registers = registersForThePodOf(rig.realServices!, host, session);
      registers.catch(() => undefined);
      if (how === "server") {
        const isOfAnother = (): true | undefined => (serversOf(host).some(({ pid }) => !servers.includes(pid)) ? true : undefined);
        const cameByItself = await until("a server to come back by itself", isOfAnother, 10_000).catch(() => false);
        if (cameByItself !== true) {
          await host.press("-l", "/mcp reconnect all");
          await until("the terminal to show the typed /mcp", async () => (((await host.state()).screen ?? "").includes("/mcp reconnect all") ? true : undefined), 20_000);
          await host.press("Enter");
          await until("Claude Code to start a new server", isOfAnother, 60_000).catch((error: unknown) => {
            throw new Refusal(`The person's /mcp reconnect all started no server: ${String(error).slice(0, 600)}`);
          });
        }
        return { servers, namedAfterMs, cameByItself, registeredAt: await registers };
      }
      // Claude Code resumes no conversation that nobody has written in.
      await prompt(marker("typed-while-no-server-runs"));
      if (serversOf(host).length > 0) throw new Refusal("A server of the plugin came back before all of Claude Code died");
      const rowsAtTheDeath = [...matching(await transcriptOf(session), session, "").map(rowText), ...heldNotes(await transcriptOf(session))];
      await host.kill();
      program = cleared;
      cleared.isInThePodOf(host);
      cleared.environment = host.environment;
      await cleared.start(true, undefined, false);
      return { servers, namedAfterMs, cameByItself: false, rowsAtTheDeath, registeredAt: await registers };
    },
    terminal: {
      goesBy,
      goesTo: (command) =>
        goesBy(command, async () => {
          await host.prompt(command);
        }),
      isNoted: (session) => [...new Bun.Glob(`**/roles/${session}.left`).scanSync({ cwd: host.root, dot: true })].length > 0,
      registers: (session) => registersForThePodOf(rig.realServices!, host, session),
      silencesTheServer: () => {
        const servers = serversOf(host).map(({ pid }) => pid);
        if (servers.length === 0) throw new Refusal("The session has no server of the plugin");
        for (const pid of servers) process.kill(pid, "SIGSTOP");
        return () => {
          const stopped = servers.splice(0);
          if (stopped.length === 0) return true;
          const now = serversOf(host).map(({ pid }) => pid);
          for (const pid of stopped) if (now.includes(pid)) process.kill(pid, "SIGCONT");
          return now.length === stopped.length && stopped.every((pid) => now.includes(pid));
        };
      },
      opensAnew: async (session) => {
        const open = of(session);
        if (open.id !== session) throw new Refusal("No program ran in that conversation before");
        now = open;
        program = open;
        if (open !== host) {
          open.isInThePodOf(host);
          open.environment = host.environment;
        }
        await open.start(true, undefined, false);
      },
    },
    resumeLeft: async () => {
      now = host;
      await host.start(true, undefined, false);
    },
    oldMayTakeIt: true,
    rows: async (session) => matching(await transcriptOf(session), session, "").map(rowText),
    heldLines: async (session) => heldNotes(await transcriptOf(session)),
    records: async (session) => hostRecords(await of(session).stored("records").catch(() => "")),
    requests,
    recordsFile: () => host.recordsPath(),
    command: { marks, text: (mark) => `/hr-native-${mark}`, ran: (mark) => model.ran(mark) },
    log: () => "",
    capture: async (label) => {
      await program.capture(label);
      if (program !== host) writeFileSync(join(host.dir, `${label}-transcript.jsonl`), await host.stored("transcript"), { mode: 0o600 });
      for (const [place, each] of clears.entries()) writeFileSync(join(host.dir, `${label}-transcript-of-the-new-conversation${place === 0 ? "" : `-${place + 1}`}.jsonl`), await each.stored("transcript").catch(() => ""), { mode: 0o600 });
    },
  };
}

const canRead = (file: string): boolean => {
  try {
    accessSync(file, constants.R_OK);
    return true;
  } catch {
    return false;
  }
};
export const claudeTellsHowManyWait = (scenarios: Scenarios, dir: string): Promise<void> => {
  const session = claudeNative(scenarios, dir);
  return tellsHowManyWait(session, () => {
    const file = session.recordsFile?.();
    if (file === undefined) throw new Refusal("The session's records are in no file here");
    const mode = statSync(file).mode & 0o777;
    chmodSync(file, 0o200);
    if (canRead(file)) {
      chmodSync(file, mode);
      throw new Refusal("This user reads the record file without the right to");
    }
    return () => chmodSync(file, mode);
  });
};
export const claudeGapsOnNative = (scenarios: Scenarios, dir: string): Promise<void> => gapsOnNative(claudeNative(scenarios, dir), () => claudeNative(scenarios, join(dir, "another-new-session")));
export const claudeEndsWithUnreadMail = (scenarios: Scenarios, dir: string): Promise<void> => endsUnreadOnNative(claudeNative(scenarios, dir));
export const claudeOriginOnNative = (scenarios: Scenarios, dir: string): Promise<void> => originOnNative(claudeNative(scenarios, dir));
export const claudeMovesThereAndBack = (scenarios: Scenarios, dir: string): Promise<void> => movesThereAndBack(claudeNative(scenarios, dir));
export const claudeWorksAtTheStoreLoss = (scenarios: Scenarios, dir: string): Promise<void> => losesMailboxes(claudeNative(scenarios, dir), "works");
export const claudeIsStoppedAtTheStoreLoss = (scenarios: Scenarios, dir: string): Promise<void> => losesMailboxes(claudeNative(scenarios, dir), "is stopped");
export const claudeNeverSeesAProject = (scenarios: Scenarios, dir: string): Promise<void> => neverSeesAProject(claudeNative(scenarios, dir));
export const claudeLosesAProject = (scenarios: Scenarios, dir: string): Promise<void> => losesAProject(claudeNative(scenarios, dir));
export const claudeStopsOnNative = (movesBack: boolean, sendsAgain: boolean, isOnTheRelay = false, asideFirst = false) => (scenarios: Scenarios, dir: string): Promise<void> => stopsOnNative(claudeNative(scenarios, dir), { movesBack, sendsAgain, isOnTheRelay, asideFirst });
export const claudeQuietCards = (then: "goes-on" | "dies" | "clears") => (scenarios: Scenarios, dir: string): Promise<void> => quietCardsOnNative(claudeNative(scenarios, dir), then);
export const claudeDiesInTheClear = (how: "server" | "all") => (scenarios: Scenarios, dir: string): Promise<void> => diesInTheClear(claudeNative(scenarios, dir), how);
export const claudeGoesBackOnTheRelay = (scenarios: Scenarios, dir: string): Promise<void> => goesBackOnTheRelay(claudeNative(scenarios, dir));
export const claudeGoesBackToTheLeft = (scenarios: Scenarios, dir: string): Promise<void> => goesBackToTheLeft(claudeNative(scenarios, dir), "in one program");
export const claudeGoesBackInNewPrograms = (scenarios: Scenarios, dir: string): Promise<void> => goesBackToTheLeft(claudeNative(scenarios, dir), "in a new program for each");
export const claudeGoesBackInANewProgram = (scenarios: Scenarios, dir: string): Promise<void> => goesBackToTheLeft(claudeNative(scenarios, dir), "in a new program for the newer one");
export const claudeClearsAfterASecondProgram = (scenarios: Scenarios, dir: string): Promise<void> => clearsAfterASecondProgram(claudeNative(scenarios, dir));
export const claudeKeepsCards = (then: "stop" | "kill") => (scenarios: Scenarios, dir: string): Promise<void> => keepsCards(claudeNative(scenarios, dir), then);
export const claudeFollowsWhileStopped = (scenarios: Scenarios, dir: string): Promise<void> => followsWhileStopped(claudeNative(scenarios, dir));
export const claudeGoesBackOnceAnswered = (how: WayBack) => (scenarios: Scenarios, dir: string): Promise<void> => goesBackToTheLeft(claudeNative(scenarios, dir), how, true);

const SETTLES_MS = 10_000;

/**
 * A trial and no check: a scratch build of the plugin reports each call of its hook on `session.append`, and answers `deny` from the second call on
 * for a message whose words begin with HOST-RECORDS-DENIED. It says when the hook runs for a note that waits behind a turn, and what a denial does.
 */
export async function claudeTriesAppends(scenarios: Scenarios, dir: string): Promise<void> {
  const calls: Json[] = [];
  const hears = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      calls.push((await request.json()) as Json);
      return new Response("heard");
    },
  });
  try {
    const session = claudeNative(scenarios, dir, { HOST_RECORDS_TRIAL_URL: `http://127.0.0.1:${hears.port}/` });
    await session.begin();
    const stores = await storesOf(session);
    await arrives(session, marker("handled-first"));
    for (const name of ["STAYS", "DENIED", "STAYSTOOL", "DENIEDTOOL"]) {
      const words = marker(name);
      const goesOn = await session.heldTurn(name.endsWith("TOOL") ? ` HOST-RECORDS-SHELL:${randomUUID()}` : "");
      let releasedAt = 0;
      try {
        await session.relay.agent(session.id(), words);
        await inTheMailbox(stores, words);
        await Bun.sleep(SETTLES_MS);
      } finally {
        releasedAt = Date.now();
        goesOn();
      }
      await Bun.sleep(SETTLES_MS);
      const atTheEndOfTheTurn = session.requests(words);
      await asks(session);
      await Bun.sleep(SETTLES_MS);
      const held = ((await session.heldLines?.(session.id())) ?? []).filter((note) => note.includes(words)).length;
      judged(session, "append-trial.jsonl", "native-tries-appends", { name, words, releasedAt, atTheEndOfTheTurn, afterAPrompt: session.requests(words), rows: await rowsWith(session, session.id(), words), held, calls: calls.filter((call) => JSON.stringify(call).includes(words)) });
    }
    await session.capture("final-native");
    writeFileSync(join(session.dir, "append-calls.jsonl"), calls.map((call) => `${JSON.stringify(call)}\n`).join(""), { mode: 0o600 });
    if (calls.length === 0) throw new Refusal("The scratch plugin reported no call of its hook");
  } finally {
    hears.stop(true);
  }
}

/** One message of a request to the model, cut down to what tells the order: the results of tools and the words that are looked for. */
const placesIn = (request: Json, words: string): readonly Json[] =>
  (((request.input as Json).messages ?? []) as Json[]).flatMap((message, place) => {
    const parts = typeof message.content === "string" ? [{ type: "text", text: message.content }] : (message.content as Json[]);
    return parts.flatMap((part, at) => {
      const text = JSON.stringify(part);
      const shells = text.match(/HOST-RECORDS-SHELL-RAN [0-9a-f-]{36}/g) ?? [];
      return text.includes(words) || shells.length > 0 ? [{ place, at, role: message.role, type: part.type, times: text.split(words).length - 1, shells }] : [];
    });
  });

/**
 * A trial and no check: a scratch build of the plugin keeps a note itself and gives it to Claude Code only at the named place: in its hook on
 * `session.append` after a tool's result (ONE, TWO and REV), at the end of a turn without a tool (PLAIN) or before the next request of the turn (STEP).
 * It says with which request the model first gets the note, and how often.
 */
export async function claudeKeepsNotes(scenarios: Scenarios, dir: string): Promise<void> {
  const calls: Json[] = [];
  const hears = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      calls.push((await request.json()) as Json);
      return new Response("heard");
    },
  });
  const { model } = scenarios;
  try {
    const session = claudeNative(scenarios, dir, { HOST_RECORDS_TRIAL_URL: `http://127.0.0.1:${hears.port}/` });
    await session.begin();
    const stores = await storesOf(session);
    await arrives(session, marker("handled-first"));
    for (const name of ["ONE", "STEP", "TWO", "REV", "PLAIN"]) {
      const words = marker(`KEPT${name}`);
      const [one, two] = [randomUUID(), randomUUID()];
      const areTwo = name === "TWO" || name === "REV";
      const from = model.requests.length;
      const late = name === "REV" ? one : two;
      if (areTwo) model.holdShell(late);
      const goesOn = await session.heldTurn(name === "PLAIN" ? "" : areTwo ? ` HOST-RECORDS-SHELLS:${one}:${two}` : ` HOST-RECORDS-SHELL:${one}`);
      let releasedAt = 0;
      let lateEndsAt: number | null = null;
      try {
        await session.relay.agent(session.id(), words);
        await inTheMailbox(stores, words);
        await Bun.sleep(SETTLES_MS);
      } finally {
        releasedAt = Date.now();
        goesOn();
        if (areTwo) {
          await until("both commands to run side by side", () => (model.ran(one) > 0 && model.ran(two) > 0 ? true : undefined), 60_000).catch((error: unknown) => console.log(`native-keeps-notes-late ${String(error).slice(0, 300)}`));
          await Bun.sleep(SETTLES_MS);
          lateEndsAt = Date.now();
          model.release(late);
        }
      }
      await Bun.sleep(3 * SETTLES_MS);
      const inTheTurn = session.requests(words);
      await asks(session);
      await Bun.sleep(SETTLES_MS);
      const requests = (model.requests as readonly Json[]).slice(from).map((request) => ({ at: request.at, messages: ((request.input as Json).messages as Json[]).length, places: placesIn(request, words) }));
      const held = ((await session.heldLines?.(session.id())) ?? []).filter((note) => note.includes(words)).length;
      judged(session, "kept-notes.jsonl", "native-keeps-notes", { name, words, one, two, late: areTwo ? late : null, releasedAt, lateEndsAt, inTheTurn, afterAPrompt: session.requests(words), rows: await rowsWith(session, session.id(), words), held, given: calls.filter((call) => call.phase === "given" && JSON.stringify(call).includes(words)), requests });
    }
    await session.capture("final-native");
    writeFileSync(join(session.dir, "append-calls.jsonl"), calls.map((call) => `${JSON.stringify(call)}\n`).join(""), { mode: 0o600 });
    if (!calls.some(({ phase }) => phase === "given")) throw new Refusal("The scratch plugin gave no note that it had kept");
  } finally {
    hears.stop(true);
  }
}

const asksOf = ({ model }: Scenarios) => ({
  asked: (mark: string): number => model.asked(mark),
  requestWith: (words: string): Json | undefined => model.requests.findLast(({ input }) => ((input.tools as Json[] | undefined) ?? []).length > 0 && JSON.stringify(input.messages).includes(words))?.input as Json | undefined,
});
export const claudeStopsBesideAQuestion = (other: "steer" | "aside", questionFirst = false) => (scenarios: Scenarios, dir: string): Promise<void> =>
  stopsBesideAQuestion(claudeNative(scenarios, dir), { asked: (mark) => scenarios.model.asked(mark), hold: (words) => scenarios.model.holdSilently(words), release: (words) => scenarios.model.release(words) }, other, questionFirst);
export const claudeCommandsOnTheRelay = (scenarios: Scenarios, dir: string): Promise<void> => commandsOnTheRelay(claudeNative(scenarios, dir), asksOf(scenarios));
export const claudeCommandsAroundAClear = (scenarios: Scenarios, dir: string): Promise<void> => commandsAroundAClear(claudeNative(scenarios, dir), asksOf(scenarios));
export const claudeLosesItsRecord = (scenarios: Scenarios, dir: string): Promise<void> => {
  const session = claudeNative(scenarios, dir);
  return losesItsRecord(session, () => {
    session.losesItsDisk!();
    return session;
  });
};
export const claudeCommandsUnderAnotherId = (scenarios: Scenarios, dir: string): Promise<void> => {
  const other = randomUUID();
  return commandsUnderAnotherId(claudeNative(scenarios, dir, { HOST_RECORDS_ENVOY_SESSION_ID: other }), other, asksOf(scenarios));
};
export const claudeSavedOnTheRelay = (then: "stop" | "goes-on") => (scenarios: Scenarios, dir: string): Promise<void> => savedOnTheRelay(claudeNative(scenarios, dir), then);
