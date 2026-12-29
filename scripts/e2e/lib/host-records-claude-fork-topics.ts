import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import {
  createReadStream,
  existsSync,
  readdirSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { interests, tag } from "./host-records-claude-handled";
import { PLUGIN_DIR_DATA } from "./host-records-claude-sessions";
import { inspect, owned, type ProcessInfo } from "./host-records-codex-process";
import { type Host, newRegistration, registeredProcess } from "./host-records-host";
import {
  DeadlineError,
  hostRecords,
  type Json,
  jsonl,
  matching,
  present,
  Refusal,
  record,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const SWITCH_MS = 3_000;
const HEARTBEATS_MS = 3_000;
const STARTS = "session-starts.jsonl";
const SERVER = "envoy-channel.js";

/** One start of a session, as Claude Code's own SessionStart hook reports it. */
interface Start {
  /** The process that ran the hook. */
  readonly program: number;
  readonly source: string;
  readonly session: string;
}

/** `by` is the terminal that a person types into, and `at` the session that it shows now. */
interface Terminal {
  readonly by: Host;
  readonly at: Host;
}

interface Followed {
  readonly plugin: string;
  readonly program: ProcessInfo;
  /** Followed, and left again before the fork. */
  readonly ended: string;
  /** Still followed at the fork. */
  readonly kept: string;
}

/** Where a plugin saves the topics of a session: in the session's replay file, or in its host records if it keeps those. */
const STORES = ["replay file", "host records"] as const;
type Store = (typeof STORES)[number];
/** The bytes of a session's own files, by what they hold. A file that does not exist is empty. */
type OwnFiles = Readonly<Record<Store, string>>;

interface HeldRegistration {
  readonly at: number;
  readonly asked: Json;
  /** The session's own files at the moment its registration came. */
  readonly files: OwnFiles;
}

const topicOf = (name: string): string =>
  `notifications.team.host-records-${name}-${randomUUID()}`;
const canonical = (topic: string): string =>
  topic.startsWith("notifications.") ? topic : `notifications.${topic}`;

/** Runs what has to stand before the behaviour that a schedule judges. A failure in it says nothing of a fork's topics. */
async function setup<T>(work: () => Promise<T>): Promise<T> {
  try {
    return await work();
  } catch (error) {
    if (error instanceof Refusal) throw error;
    const reason = error instanceof Error ? error.message : String(error);
    throw new Refusal(`The run did not reach what it judges: ${reason}`, { cause: error });
  }
}

/** The plugin that has to run. With `--base`, `HOST_RECORDS_STAYS_ON_BASE` has to name it, so that neither runs by mistake. */
function pluginOf({ rig, selection }: Scenarios): string {
  const onBase = process.env.HOST_RECORDS_STAYS_ON_BASE;
  if (selection.base === undefined) {
    if (onBase === "1")
      throw new Refusal("HOST_RECORDS_STAYS_ON_BASE=1 requires --base <40-hex commit>");
    return rig.plugin;
  }
  if (onBase === "0") return rig.plugin;
  if (onBase !== "1")
    throw new Refusal(
      "With --base, set HOST_RECORDS_STAYS_ON_BASE to 1 for the base's plugin or to 0 for the head's"
    );
  if (!rig.basePlugin) throw new Refusal("The stack packed no plugin of --base");
  return rig.basePlugin;
}

/** A terminal in which Claude Code itself writes down each start of a session. */
function openTerminal(scenarios: Scenarios, dir: string): Host {
  const host = scenarios.host(dir, true);
  host.pluginData = PLUGIN_DIR_DATA;
  const report = `input=$(cat); printf '{"program":%s,"hook":%s}\\n' "$PPID" "$input" >> '${join(dir, STARTS)}'`;
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: {
      SessionStart: [
        { hooks: [{ type: "command", command: "sh", args: ["-c", report], timeout: 20 }] },
      ],
    },
  });
  return host;
}

/** A host for another session on the files of `first`. */
function besides(scenarios: Scenarios, first: Host, name: string, id?: string): Host {
  const next = scenarios.host(join(first.dir, name), true, id, undefined, first.root);
  next.pluginData = first.pluginData;
  next.generation = first.generation;
  return next;
}

function startsOf(dir: string): Start[] {
  return jsonl(present(join(dir, STARTS))).map(({ program, hook }) => ({
    program,
    source: hook.source,
    session: hook.session_id,
  }));
}

/** The start that follows `known` others, which has to be the expected one. */
async function started(dir: string, known: number, expected: Partial<Start>): Promise<Start> {
  const start = await until(
    `Claude Code's own SessionStart hook for ${JSON.stringify(expected)}`,
    () => startsOf(dir)[known]
  );
  for (const [name, value] of Object.entries(expected))
    assert.equal(
      start[name as keyof Start],
      value,
      `Claude Code reported ${JSON.stringify(start)}, not ${JSON.stringify(expected)}`
    );
  return start;
}

async function sha256(path: string): Promise<string> {
  const hash = createHash("sha256");
  for await (const bytes of createReadStream(path)) hash.update(bytes);
  return hash.digest("hex");
}

/** Starts a session's program, and notes which Claude Code and which plugin really run, with the digests of their files. */
async function launched(
  scenarios: Scenarios,
  host: Host,
  dir: string,
  plugin: string,
  source: "startup" | "resume" | "fork"
): Promise<ProcessInfo> {
  const { rig, selection } = scenarios;
  const known = startsOf(dir).length;
  await host.start(source === "resume", plugin);
  const { program } = await started(dir, known, { source, session: host.id });
  const claude = inspect(program);
  assert(
    claude !== undefined && claude.exe === realpathSync(rig.claude),
    `The SessionStart hook was not run by Claude Code itself: ${JSON.stringify(claude)}`
  );
  const servers = owned((environment) =>
    environment.includes(`HOST_RECORDS_RUN=${host.run}`)
  ).filter(({ argv }) => argv[1]?.endsWith(SERVER));
  const expected = join(plugin, "dist", SERVER);
  record(join(dir, "programs.jsonl"), {
    at: Date.now(),
    session: host.id,
    source,
    claude: { ...claude, sha256: await sha256(claude.exe) },
    plugin: {
      build: plugin === rig.plugin ? "head" : selection.base,
      expected,
      loaded: await Promise.all(
        servers.map(async (server) => ({ ...server, sha256: await sha256(server.argv[1]!) }))
      ),
    },
  });
  assert(
    servers.length > 0 && servers.every(({ argv }) => argv[1] === expected),
    `The session loaded ${JSON.stringify(servers.map(({ argv }) => argv[1]))}, not ${expected}`
  );
  return claude;
}

/** Types a command that moves the running program to another session, and gives the session that Claude Code then names. */
async function switched(
  first: Host,
  program: ProcessInfo,
  command: string,
  expected: Partial<Start>
): Promise<string> {
  const known = startsOf(first.dir).length;
  await first.prompt(command);
  const { session } = await started(first.dir, known, { ...expected, program: program.pid });
  assert.equal(
    inspect(program.pid)?.started,
    program.started,
    `${command} did not stay in the running program`
  );
  return session;
}

function isSaved({ root, id }: Host): boolean {
  const projects = join(root, "config", "projects");
  return readdirSync(projects).some((name) => existsSync(join(projects, name, `${id}.jsonl`)));
}

/** Types a prompt and waits for it in the session's own transcript, which Claude Code may make only then. */
async function typedInto(scenarios: Scenarios, { by, at }: Terminal): Promise<void> {
  await Bun.sleep(SWITCH_MS);
  const words = tag("typed-after-the-switch");
  await by.prompt(words);
  await until(`Claude Code to save a transcript of ${at.id}`, () =>
    isSaved(at) ? true : undefined
  );
  await scenarios.shown(at, words);
}

function registered({ rig }: Scenarios, { id }: Host): Promise<void> {
  return newRegistration(
    rig.listener,
    id,
    undefined,
    `the listener to register the session ${id}`,
    120_000
  );
}

async function follow(
  scenarios: Scenarios,
  { by, at }: Terminal,
  topic: string,
  leaves = false
): Promise<void> {
  await by.prompt(`HOST-RECORDS-${leaves ? "UNFOLLOW" : "FOLLOW"}:${topic}`);
  await until(`the listener to ${leaves ? "drop" : "take"} the follow of ${topic}`, async () =>
    (await interests(scenarios, at)).includes(topic) !== leaves ? true : undefined
  );
}

/**
 * Puts one message on each topic and then one to the session itself, and compares what the session shows.
 * Envoy hands a session its mail in the stream's order, so the last message bounds the wait for the others.
 */
async function topicMail(
  scenarios: Scenarios,
  session: Host,
  who: string,
  label: string,
  expected: Readonly<Record<string, 0 | 1>>
): Promise<void> {
  const { relay } = scenarios;
  const since = relay.deliveries.length;
  const mails = Object.entries(expected).map(([topic, shows]) => ({
    topic,
    shows,
    words: tag(label),
  }));
  for (const { topic, words } of mails) await relay.publish(session.id, words, {}, topic);
  const direct = tag(`${label}-direct`);
  await relay.publish(session.id, direct);
  await scenarios.shown(session, direct);
  await relay.settled(session.id, direct, since);

  const look = async () => {
    const transcript = await session.stored("transcript");
    return mails.map((mail) => ({
      ...mail,
      rows: matching(transcript, session.id, mail.words).length,
      frames: relay.deliveries
        .slice(since)
        .filter((row) => row.session === session.id && row.data.includes(mail.words)).length,
    }));
  };
  await until(`${who} to show the mail on each topic that it follows`, async () =>
    (await look()).every(({ shows, rows }) => rows >= shows) ? true : undefined
  ).catch((error: unknown) => {
    if (!(error instanceof DeadlineError)) throw error;
  });
  await Bun.sleep(HEARTBEATS_MS);
  const seen = await look();
  record(join(session.dir, "topic-mail.jsonl"), {
    at: Date.now(),
    label,
    session: session.id,
    interests: await interests(scenarios, session),
    direct,
    seen,
  });
  for (const name of ["transcript", "records"] as const)
    writeFileSync(join(session.dir, `${label}-${name}.jsonl`), await session.stored(name), {
      mode: 0o600,
    });
  writeFileSync(join(session.dir, `${label}-replay.json`), ownFiles(session)["replay file"], {
    mode: 0o600,
  });

  for (const { topic, shows, words, rows, frames } of seen) {
    const found = `${topic} (${rows} rows, ${frames} frames)`;
    if (shows === 1) {
      assert.equal(rows, 1, `${who} did not show once the mail on a topic that it follows: ${found}`);
      await relay.settled(session.id, words, since);
    } else
      assert(
        rows === 0 && frames === 0,
        `${who} got mail on a topic that it does not follow: ${found}`
      );
  }
}

/** Starts the session, has it follow two topics and get mail on both, and has it leave one of them. */
async function following(scenarios: Scenarios, first: Host): Promise<Followed> {
  const plugin = pluginOf(scenarios);
  const program = await launched(scenarios, first, first.dir, plugin, "startup");
  const terminal = { by: first, at: first };
  const ended = topicOf("ended");
  const kept = topicOf("kept");
  for (const topic of [ended, kept]) await follow(scenarios, terminal, topic);
  await topicMail(scenarios, first, "The session before the fork", "before-the-fork", {
    [ended]: 1,
    [kept]: 1,
  });
  await follow(scenarios, terminal, ended, true);
  return { plugin, program, ended, kept };
}

/** Types `/branch`, Claude Code's fork that goes on in the running program, and gives the session that it made. */
async function forked(scenarios: Scenarios, first: Host, program: ProcessInfo): Promise<Host> {
  const command = `/branch host-records-${randomUUID().slice(0, 8)}`;
  const session = await switched(first, program, command, { source: "fork" });
  assert.notEqual(session, first.id, "The fork kept the id of the session that it came from");
  return besides(scenarios, first, "fork", session);
}

/** The fork's own transcript has to name the first session, and only that one, as its source. */
async function assertForkOf(first: Host, fork: Host): Promise<void> {
  const sources = new Set(
    jsonl(await fork.stored("transcript")).flatMap(({ forkedFrom }) => forkedFrom?.sessionId ?? [])
  );
  assert.deepEqual(
    [...sources],
    [first.id],
    `Claude Code's transcript of ${fork.id} names ${JSON.stringify([...sources])} as its source, not ${first.id}`
  );
}

/** A fork in the running program keeps what the session follows at that moment, and still has it after a kill. */
async function forkKeepsTopics(scenarios: Scenarios, dir: string): Promise<void> {
  const first = openTerminal(scenarios, dir);
  const { plugin, fork, topics } = await setup(async () => {
    const { plugin, program, ended, kept } = await following(scenarios, first);
    const fork = await forked(scenarios, first, program);
    await typedInto(scenarios, { by: first, at: fork });
    await assertForkOf(first, fork);
    return { plugin, fork, topics: { [ended]: 0, [kept]: 1 } as const };
  });
  await registered(scenarios, fork);
  await topicMail(scenarios, fork, "The fork in the running program", "in-the-fork", topics);
  await first.capture("before-the-kill");
  await first.kill();
  await launched(scenarios, fork, dir, plugin, "resume");
  await topicMail(scenarios, fork, "The restarted fork", "in-the-restarted-fork", topics);
}

/** A route to the listener that passes everything on, but keeps back the registration of each session other than `first`. */
function holdOtherRegistrations(first: Host): {
  readonly held: readonly HeldRegistration[];
  readonly close: () => void;
} {
  const { listener } = first.rig;
  const held: HeldRegistration[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const body = await request.text();
      if (pathname === "/v1/interests/subscribe") {
        const asked = JSON.parse(body) as Json;
        if (asked.session_id !== first.id) {
          held.push({ at: Date.now(), asked, files: ownFiles(first, asked.session_id) });
          return new Promise<Response>(() => {});
        }
      }
      const headers = new Headers(request.headers);
      for (const name of ["host", "accept-encoding"]) headers.delete(name);
      const answer = await fetch(`${listener}${pathname}${search}`, {
        method: request.method,
        headers,
        body: body === "" ? null : body,
        redirect: "manual",
      });
      const answered = new Headers(answer.headers);
      answered.delete("content-length");
      return new Response([204, 304].includes(answer.status) ? null : await answer.arrayBuffer(), {
        status: answer.status,
        headers: answered,
      });
    },
  });
  const launch = first.launch.bind(first);
  first.launch = (...input) => ({
    ...launch(...input),
    listener: `http://127.0.0.1:${server.port}`,
  });
  return { held, close: () => void server.stop(true) };
}

/** The files that the plugin keeps for a session, in the directories of `host`. */
function ownFiles(host: Host, session = host.id): OwnFiles {
  const replay = `replay-${encodeURIComponent(session)}.json`;
  return {
    "replay file": present(join(host.root, "config", host.pluginData, replay)),
    "host records": present(host.recordsFile().replace(host.id, session)),
  };
}

function keepFiles(files: OwnFiles, dir: string, label: string): void {
  writeFileSync(join(dir, `${label}-replay.json`), files["replay file"], { mode: 0o600 });
  writeFileSync(join(dir, `${label}-records.jsonl`), files["host records"], { mode: 0o600 });
}

function topicsIn(list: unknown): string[] {
  assert(
    Array.isArray(list) && list.every((topic) => typeof topic === "string"),
    `${JSON.stringify(list)} is no list of topics`
  );
  return list.map(canonical);
}

/** The list in a replay file, or `undefined` where the plugin saved none. */
function replayTopics(raw: string): string[] | undefined {
  if (raw === "") return undefined;
  const { state, ledger } = JSON.parse(raw) as Json;
  assert(Array.isArray(ledger), "It has no ledger");
  return state === undefined ? undefined : topicsIn(state.topics);
}

/** The list that the session's follow changes leave, or `undefined` where the plugin saved none. */
function recordTopics(raw: string, session: string): string[] | undefined {
  let topics: Set<string> | undefined;
  for (const { kind, sessionId, payload } of hostRecords(raw)) {
    if (kind !== "follow-change" || sessionId !== session) continue;
    const { operation, added, removed } = payload;
    if (operation === "replace") topics = new Set(topicsIn(payload.topics));
    else {
      assert(
        operation === "change" && added !== undefined && removed !== undefined,
        `It has the follow change ${JSON.stringify(payload)}`
      );
      topics ??= new Set();
      for (const topic of topicsIn(removed.topics ?? [])) topics.delete(topic);
      for (const topic of topicsIn(added.topics ?? [])) topics.add(topic);
    }
  }
  return topics && [...topics];
}

/** Each list of topics that a session's own files hold. */
function savedLists(files: OwnFiles, session: string): Partial<Record<Store, string[]>> {
  const read: Readonly<Record<Store, (raw: string, session: string) => string[] | undefined>> = {
    "replay file": replayTopics,
    "host records": recordTopics,
  };
  const lists: Partial<Record<Store, string[]>> = {};
  for (const store of STORES) {
    try {
      const topics = read[store](files[store], session);
      if (topics !== undefined) lists[store] = topics;
    } catch (error) {
      throw new Refusal(
        `The ${store} of ${session} has a form that this fixture does not know: ${String(error)}`,
        { cause: error }
      );
    }
  }
  return lists;
}

function hasOnlyKept(
  topics: readonly string[] | undefined,
  { ended, kept }: Pick<Followed, "ended" | "kept">
): boolean {
  return topics !== undefined && topics.includes(kept) && !topics.includes(ended);
}

/** Where this build saves the topics of a session, as the files that it wrote for `first` show. */
function storeOf(first: Host, followed: Pick<Followed, "ended" | "kept">): Promise<Store> {
  const lists = () => savedLists(ownFiles(first), first.id);
  return until(
    `the session ${first.id} to save the topics that it follows`,
    () => {
      const saved = lists();
      if (STORES.every((store) => saved[store] !== undefined))
        throw new Refusal(
          `The session ${first.id} has a list of topics in both of its files, so neither shows what a restart reads: ${JSON.stringify(saved)}`
        );
      return STORES.find((store) => hasOnlyKept(saved[store], followed));
    },
    60_000,
    lists
  );
}

/** The topics that a session has saved where this build saves them. */
function savedTopics(files: OwnFiles, session: string, store: Store): string[] {
  const lists = savedLists(files, session);
  const other = STORES.find((each) => each !== store && lists[each] !== undefined);
  if (other !== undefined)
    throw new Refusal(
      `The session ${session} has a list of topics in its ${other} too, and the session before it had one only in its ${store}`
    );
  return lists[store] ?? [];
}

/** Takes the listener's own list of a session away, so that the session's next start finds only what it saved itself. */
async function forgottenByListener({ rig, relay }: Scenarios, { id }: Host): Promise<void> {
  await relay.deleteInterestRow(id);
  await until(`the listener to have no topics of ${id}`, async () => {
    const answer = await fetch(`${rig.listener}/v1/interests/${id}`, {
      signal: AbortSignal.timeout(5_000),
    });
    return answer.status === 404 ? true : undefined;
  });
}

/** A kill while the fork's first registration is on its way leaves its topics to the list that the fork saved itself. */
async function forkKilledBeforeRegistration(scenarios: Scenarios, dir: string): Promise<void> {
  const first = openTerminal(scenarios, dir);
  const route = holdOtherRegistrations(first);
  try {
    const { plugin, fork, followed, store } = await setup(async () => {
      const { plugin, program, ...followed } = await following(scenarios, first);
      const store = await storeOf(first, followed);
      return { plugin, followed, store, fork: await forked(scenarios, first, program) };
    });
    const { ended, kept } = followed;
    const { at, asked, files } = await until(
      "the fork to ask the listener for its registration",
      () => route.held[0],
      120_000
    );
    keepFiles(files, fork.dir, "at-the-registration");
    await setup(async () => {
      assert.equal(asked.session_id, fork.id, "Another session asked for a registration");
    });
    const askedFor = ((asked.topics ?? []) as string[]).map(canonical);
    const saved = savedTopics(files, fork.id, store);
    record(join(dir, "held-registration.jsonl"), {
      at,
      session: fork.id,
      store,
      ended,
      kept,
      asked: askedFor,
      saved,
    });
    await setup(async () => {
      // Claude Code resumes only a saved conversation, so a prompt goes first where the fork has none yet.
      if (!isSaved(fork)) await typedInto(scenarios, { by: first, at: fork });
      await assertForkOf(first, fork);
      assert.equal(
        await registeredProcess(scenarios.rig.listener, fork.id),
        undefined,
        "The listener had the fork before the kill"
      );
    });
    await first.kill();
    const left = ownFiles(fork);
    keepFiles(left, fork.dir, "at-the-kill");
    const savedAtTheKill = savedTopics(left, fork.id, store);
    await setup(() => forgottenByListener(scenarios, fork));
    record(join(dir, "held-registration.jsonl"), {
      at: Date.now(),
      session: fork.id,
      requestsHeld: route.held.length,
      savedAtTheKill,
    });
    await launched(scenarios, fork, dir, plugin, "resume");
    // A list that is lost and one that is saved too late can end alike, so a failure tells both what was saved and what showed.
    const lost = await topicMail(
      scenarios,
      fork,
      "The fork that was killed before its registration",
      "after-the-kill",
      { [ended]: 0, [kept]: 1 }
    ).then(
      () => undefined,
      (error: unknown) => error
    );
    const found = `${JSON.stringify({ store, ended, kept, asked: askedFor, saved, savedAtTheKill })}. After the kill: ${lost === undefined ? "the right mail showed" : String(lost)}`;
    if (!hasOnlyKept(saved, followed))
      throw new Error(
        `The fork asked for its registration before its own saved list held its topics: ${found}`,
        { cause: lost }
      );
    if (!hasOnlyKept(savedAtTheKill, followed))
      throw new Error(`The fork's own saved list lost its topics before the kill: ${found}`, {
        cause: lost,
      });
    if (lost !== undefined) throw lost;
  } finally {
    route.close();
  }
}

/** `/clear` in a fork that follows a topic starts a session without it, and `/resume` gives the fork, and then the first session, its own again. */
async function clearAfterFork(scenarios: Scenarios, dir: string): Promise<void> {
  const first = openTerminal(scenarios, dir);
  const { program, fork, cleared, ended, kept } = await setup(async () => {
    const { program, ended, kept } = await following(scenarios, first);
    const fork = await forked(scenarios, first, program);
    await typedInto(scenarios, { by: first, at: fork });
    await assertForkOf(first, fork);
    await registered(scenarios, fork);
    await topicMail(scenarios, fork, "The fork before its /clear", "before-the-clear", {
      [ended]: 0,
      [kept]: 1,
    });
    const session = await switched(first, program, "/clear", { source: "clear" });
    const cleared = besides(scenarios, first, "after-clear", session);
    await typedInto(scenarios, { by: first, at: cleared });
    return { program, fork, cleared, ended, kept };
  });
  await registered(scenarios, cleared);
  await topicMail(scenarios, cleared, "The session after /clear", "after-the-clear", {
    [ended]: 0,
    [kept]: 0,
  });

  const own = topicOf("cleared");
  await follow(scenarios, { by: first, at: cleared }, own);
  for (const [session, who] of [
    [fork, "The session that /clear replaced, after its /resume"],
    [first, "The first session after its /resume"],
  ] as const) {
    await setup(async () => {
      await switched(first, program, `/resume ${session.id}`, {
        source: "resume",
        session: session.id,
      });
      await typedInto(scenarios, { by: first, at: session });
    });
    await registered(scenarios, session);
    await topicMail(scenarios, session, who, "after-the-resume", {
      [ended]: 0,
      [own]: 0,
      [kept]: 1,
    });
  }
}

/** A fork that another program opens, with `--fork-session`, follows nothing. */
async function forkInANewProcess(scenarios: Scenarios, dir: string): Promise<void> {
  const first = openTerminal(scenarios, dir);
  const { fork, ended, kept } = await setup(async () => {
    const { plugin, program, ended, kept } = await following(scenarios, first);
    await first.capture("before-the-kill");
    await first.kill();
    const fork = besides(scenarios, first, "fork");
    fork.forkFrom = first.id;
    const next = await launched(scenarios, fork, dir, plugin, "fork");
    assert.notDeepEqual(
      [next.pid, next.started],
      [program.pid, program.started],
      "The fork did not get a program of its own"
    );
    return { fork, ended, kept };
  });
  await topicMail(scenarios, fork, "The fork in a new program", "in-the-new-program", {
    [ended]: 0,
    [kept]: 0,
  });
}

export const claudeForkTopics: Readonly<
  Partial<Record<string, (scenarios: Scenarios, dir: string) => Promise<void>>>
> = {
  "fork-keeps-topics": forkKeepsTopics,
  "fork-killed-before-registration": forkKilledBeforeRegistration,
  "clear-after-fork": clearAfterFork,
  "fork-in-a-new-process": forkInANewProcess,
};
