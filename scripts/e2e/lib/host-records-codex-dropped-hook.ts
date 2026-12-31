import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, type FSWatcher, mkdirSync, readdirSync, readFileSync, readlinkSync, statSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  asSetup,
  codeModeConfig,
  escapeEndsScripts,
  isAnsweredRow,
  isAskedRow,
  isCodeMode,
  locatedRows,
  premise,
  reached,
  requireToolMode,
  requireToolOf,
  rowOutput,
} from "./host-records-codex-code-mode";
import { type CodexHost, marker } from "./host-records-codex-host";
import { inspect, type ProcessInfo, signal } from "./host-records-codex-process";
import { type ShownRow, turnEnded } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { DeadlineError, type Json, Process, present, Refusal, record, until } from "./host-records-runtime";

const OLD_D_SOURCE = "dec5ec719e74cee2dbc16d58b82b62f3326f426a";
/** Codex ends a hook after 10 seconds, so one that ends later than this can have met that limit. */
export const HOOK_ENDS_BY_MS = 9_000;
const OBSERVE_MS = 120_000;
const QUIET_MS = 15_000;
const HELD_MS = 1_250;
const RECOVER_MS = 4_000;

async function captureHookInput(host: CodexHost, version: string, log: string): Promise<string> {
  const root = join(host.codexHome, "plugins", "cache", host.market, "codex-envoy", version);
  const hooksPath = join(root, "hooks", "hooks.json");
  const hooks = JSON.parse(readFileSync(hooksPath, "utf8")) as Json;
  const commands = (hooks.hooks.PostToolUse as Json[]).flatMap((group) => group.hooks as Json[]);
  const original = String(commands[0]?.command);
  const rootVariable =
    /^bun --no-env-file --config=\/dev\/null "\$\{(PLUGIN_ROOT|CLAUDE_PLUGIN_ROOT)\}\/dist\/codex-tool-hook\.js"$/.exec(original)?.[1];
  if (commands.length !== 1 || commands[0]!.type !== "command" ||
      rootVariable === undefined || commands[0]!.timeout !== 10)
    throw new Refusal("Expected exactly one original Bun PostToolUse command with its native 10-second timeout");
  const bundle = join(root, "dist", "codex-tool-hook.js");
  const digest = createHash("sha256").update(readFileSync(bundle)).digest("hex");
  const evidence = join(host.dir, "native-hook-input");
  mkdirSync(evidence, { recursive: true });
  const wrapper = join(evidence, "capture.sh");
  const quote = (value: string): string => `'${value.replaceAll("'", "'\\''")}'`;
  writeFileSync(wrapper, [
    "#!/usr/bin/env bash",
    "set -u",
    `export ${rootVariable}=${quote(root)}`,
    `evidence=${quote(evidence)}`,
    'printf \'%s %s\\n\' "$$" "$$" >"$evidence/hook-$$.pids"',
    `exec ${original} < <(exec tee "$evidence/hook-$$.stdin")`,
    "",
  ].join("\n"), { mode: 0o700 });
  writeFileSync(join(evidence, "original-hooks.json"), readFileSync(hooksPath));
  commands[0]!.command = `bash ${quote(wrapper)}`;
  writeFileSync(hooksPath, JSON.stringify(hooks, null, 2));
  assert.equal(createHash("sha256").update(readFileSync(bundle)).digest("hex"), digest,
    "The instrumentation changed the original hook bundle");
  record(log, {
    at: Date.now(), phase: "passive-stdin-capture", hooksPath, original, command: commands[0],
    bundle, sha256: digest, wrapper,
    invariants: "tee copies actual stdin unchanged; exec preserves the original direct-child PID, Bun argv, stdout and exit status; native timeout remains 10; no synthetic output or take",
  });
  const server = new Process(
    [host.install.binary, "app-server", "--stdio"], join(evidence, "trust"), host.env(), host.cwd
  );
  let serial = 0;
  const call = async (method: string, params: Json): Promise<Json> => {
    const id = ++serial;
    server.write({ jsonrpc: "2.0", id, method, params });
    const reply = await reached(`passive-hook trust ${method}`, () => {
      const found = server.rows.find((row) => row.id === id);
      if (!found && server.child.exitCode !== null)
        throw new Refusal(`Codex exited while trusting passive hook capture: ${server.child.exitCode}`);
      return found;
    }, 30_000);
    assert(!reply.error, `Codex refused passive hook capture trust: ${JSON.stringify(reply.error)}`);
    return reply.result;
  };
  try {
    await call("initialize", {
      clientInfo: { name: "host-records-proof", version: "1" },
      capabilities: { experimentalApi: true },
    });
    server.write({ jsonrpc: "2.0", method: "initialized" });
    const listed = await call("hooks/list", { cwds: [host.cwd] });
    const pluginHooks = listed.data.flatMap((entry: Json) => entry.hooks)
      .filter((hook: Json) => hook.pluginId?.includes("codex-envoy")) as Json[];
    assert(pluginHooks.length >= 3, "Codex did not discover the instrumented installed plugin hooks");
    await call("config/batchWrite", {
      edits: pluginHooks.map((hook) => ({
        keyPath: `hooks.state.${JSON.stringify(hook.key)}.trusted_hash`,
        value: hook.currentHash, mergeStrategy: "upsert",
      })),
    });
    const after = await call("hooks/list", { cwds: [host.cwd] });
    const trusted = after.data.flatMap((entry: Json) => entry.hooks)
      .filter((hook: Json) => hook.pluginId?.includes("codex-envoy")) as Json[];
    assert(trusted.length >= 3 && trusted.every((hook) => hook.trustStatus === "trusted"),
      "Codex did not trust the passive stdin capture command");
  } finally {
    server.child.stdin.end();
    const ended = await Promise.race([
      server.exited,
      Bun.sleep(5_000).then(() => "still-running" as const),
    ]);
    if (ended === "still-running") await server.kill();
  }
  return evidence;
}

/** The files under a directory, without those that the plugin renames or removes while this reads them. */
export function files(directory: string): { path: string; raw: string }[] {
  const unlessGone = <T>(read: () => T[]): T[] => {
    try {
      return read();
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
      throw error;
    }
  };
  return unlessGone(() => readdirSync(directory, { withFileTypes: true })).flatMap((entry) => {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) return files(path);
    return entry.isFile() ? unlessGone(() => [{ path, raw: readFileSync(path, "utf8") }]) : [];
  });
}

function hookProcesses(host: CodexHost, engine: number): ProcessInfo[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((name) => {
      try {
        const found = inspect(Number(name));
        if (!found || !found.argv.some((arg) => arg.endsWith("/codex-tool-hook.js"))) return [];
        const env = readFileSync(`/proc/${name}/environ`, "utf8").split("\0");
        if (!env.includes(`CODEX_HOME=${host.codexHome}`) || !env.includes(`HOME=${host.home}`)) return [];
        let ancestor: ProcessInfo | undefined = found;
        const seen = new Set<number>();
        while (ancestor && !seen.has(ancestor.pid)) {
          if (ancestor.parent === engine) return [found];
          seen.add(ancestor.pid);
          ancestor = inspect(ancestor.parent);
        }
        return [];
      } catch (error) {
        if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) return [];
        throw error;
      }
    });
}

function processEvidence(found: ProcessInfo): Json {
  const read = (path: string): string | undefined => {
    try { return readFileSync(path, "utf8"); } catch { return undefined; }
  };
  let stdin: string | undefined;
  try { stdin = readlinkSync(`/proc/${found.pid}/fd/0`); } catch {}
  const stat = read(`/proc/${found.pid}/stat`);
  const fields = stat?.slice(stat.lastIndexOf(")") + 2).split(" ");
  return {
    ...found,
    stdin,
    status: read(`/proc/${found.pid}/status`),
    processGroup: fields?.[2], session: fields?.[3],
    environment: read(`/proc/${found.pid}/environ`)?.split("\0").filter((entry) =>
      /^(HOME|CODEX_HOME|HOST_RECORDS_CODEX_RUN|LEGION_HOST_RECORDS_PROOF_DIR|CODEX_PLUGIN_DATA|CLAUDE_PLUGIN_DATA|PLUGIN_ROOT)=/.test(entry)
    ),
    stdinBytesCaptured: false,
  };
}

export function sameProcess(found: ProcessInfo): boolean {
  return inspect(found.pid)?.started === found.started;
}

export function inboxFiles(host: CodexHost): { path: string; raw: string }[] {
  return files(join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread)));
}

/** Fails where the plugin gave the message by any other way than the hook that took it. */
export function requireGivenByTheHookAlone(
  { host }: OpenedHost,
  { id, words, waiting }: SentDuringTool
): void {
  assert(!existsSync(waiting.path), "The plugin put the message back while its hook had it");
  const other = inboxFiles(host).filter(({ path, raw }) =>
    /\/(?:waiting|sent|queued)\//.test(path) && (raw.includes(id) || raw.includes(words)));
  assert.deepEqual(other.map(({ path }) => path), [],
    "The plugin gave the message to another way while its hook had it");
  assert.equal(host.queues.of(words).length, 0, "The plugin queued the message that its hook had");
  assert(!host.records().some(({ kind, payload }) => kind === "queued-input" && JSON.stringify(payload).includes(id)),
    "The plugin recorded a queued input for the message that its hook had");
}

export function requireAlive(host: CodexHost, engine: ProcessInfo, plugins: readonly ProcessInfo[]): void {
  assert(sameProcess(engine), "The original Codex engine ended or was replaced");
  for (const plugin of plugins) assert(sameProcess(plugin), "An original plugin process ended or was replaced");
  assert.equal(host.generation, 1, "The fixture restarted or upgraded the host");
}

export async function capture(
  scenarios: CodexScenarios,
  host: CodexHost,
  label: string,
  words: string,
  id: string,
  extra: Json = {}
): Promise<void> {
  const own = join(host.dir, label);
  mkdirSync(own, { recursive: true });
  writeFileSync(join(own, "inbox.json"), JSON.stringify(inboxFiles(host), null, 2));
  writeFileSync(join(own, "hook-inputs.json"), JSON.stringify(files(join(host.dir, "native-hook-input")), null, 2));
  writeFileSync(join(own, "model-requests.json"), JSON.stringify(scenarios.model.requests.filter(({ thread }) => thread === host.thread), null, 2));
  const deliveries = scenarios.relay.deliveries.filter((delivery) => delivery.session === host.id && delivery.data.includes(words));
  writeFileSync(join(own, "state.json"), JSON.stringify({
    at: Date.now(), id, words, thread: host.thread, generation: host.generation,
    records: host.records(), events: host.events(),
    shown: host.shown(words).map(({ rollout, ...row }) => ({ ...row, rollout: rollout.path })),
    queueRuns: host.queues.of(words), deliveries,
    replies: deliveries.flatMap((delivery) => scenarios.relay.answers(delivery)),
    processes: host.pluginProcesses(), turnEnded: turnEnded(host.rollouts(), host.thread), ...extra,
  }, null, 2));
  try {
    writeFileSync(join(own, "dispatch-message.json"), JSON.stringify(await scenarios.relay.messageThread(id), null, 2));
  } finally {
    await host.capture(label);
  }
}

/** What a run leaves to its `finally`: the message that it sent, and the hook that it holds still. */
export interface HookRun {
  id: string;
  stopped?: ProcessInfo;
}

export interface OpenedHost {
  readonly host: CodexHost;
  readonly engine: ProcessInfo;
  readonly plugins: readonly ProcessInfo[];
  readonly hookInputs: string;
  readonly log: string;
}

export interface SentDuringTool {
  readonly tool: string;
  readonly words: string;
  readonly id: string;
  readonly floor: number;
  readonly delivery: Json;
  readonly inbox: string;
  readonly entry: string;
  readonly waiting: { readonly path: string; readonly raw: string };
  readonly takenPath: string;
  /** The hooks that had started before the tool. */
  readonly before: ReadonlySet<string>;
}

/**
 * What a hook saves in `takes/<entry>/<id>.json` before it takes a message. The plugin removes it once the message is
 * settled or goes back. The same `id`, one for each hook process, names the hook's last note.
 */
export interface TakeNote {
  readonly id: string;
  readonly hook: { readonly pid: number; readonly started: string };
  readonly codex: { readonly pid: number; readonly started: string };
  readonly turnId: string | null;
  readonly toolUseId: string | null;
}

export interface TakenHook {
  readonly hook: ProcessInfo;
  readonly startedAt: number;
  readonly input: Json;
  readonly stdinPath: string;
  readonly toolRows: Json;
  readonly note: TakeNote;
  readonly evidence: Json;
}

function takeNotes({ inbox, entry }: SentDuringTool): TakeNote[] {
  return files(join(inbox, "takes", entry)).flatMap(({ path, raw }) => {
    // The hook writes each note under a name that ends in `.tmp`, and only the final name counts.
    const id = /\/([0-9a-f-]{36})\.json$/.exec(path)?.[1];
    return id === undefined ? [] : [{ ...(JSON.parse(raw) as Omit<TakeNote, "id">), id }];
  });
}

const watchedInboxes = new Set<string>();
const seenFinished = new Map<string, Json>();

/** Notes each finished note under its final name. The plugin removes the note once the message's row is found. */
function watchFinishedNotes(inbox: string, log: string): void {
  if (watchedInboxes.has(inbox)) return;
  watchedInboxes.add(inbox);
  const directory = join(inbox, "finished");
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const watcher = watch(directory, (_event, filename) => {
    const id = /^([0-9a-f-]{36})\.json$/.exec(filename?.toString() ?? "")?.[1];
    if (id === undefined || typeof seenFinished.get(id)?.content === "string") return;
    const at = seenFinished.get(id)?.at ?? Date.now();
    const content = present(join(directory, `${id}.json`)) || undefined;
    seenFinished.set(id, { at, content });
    record(log, { at: Date.now(), phase: "finished-note-seen", id, content: content ?? null });
  });
  watcher.on("error", (error) => record(log, { at: Date.now(), phase: "finished-note-watch-ended", error: String(error) }));
  watcher.unref();
}

/** The last note of a hook, `{ at }`, which it saves after its whole output: as it stands, or as the watch saw it. */
export function finishedNote({ inbox }: SentDuringTool, { id }: TakeNote): Json | undefined {
  const raw = present(join(inbox, "finished", `${id}.json`));
  if (raw !== "") return JSON.parse(raw) as Json;
  const seen = seenFinished.get(id);
  if (seen === undefined) return undefined;
  return typeof seen.content === "string" ? (JSON.parse(seen.content) as Json) : { at: seen.at, onlyItsNameWasSeen: true };
}

/** Refuses notes that are not those of one take, by the hook whose process and input this run knows. */
function requireNoteOf(
  notes: readonly TakeNote[],
  { pid, started }: { pid: number; started?: string },
  input: Json
): TakeNote {
  const [note] = notes;
  premise(note !== undefined && notes.length === 1, `The take of the message has ${notes.length} notes, not one`);
  premise(note.hook.pid === pid && (started === undefined || note.hook.started === started) &&
    note.turnId === input.turn_id && note.toolUseId === input.tool_use_id,
    `The note of the take is not that of the captured hook ${pid}: ${JSON.stringify(note)}`);
  return note;
}

export function hookPidFiles(hookInputs: string): string[] {
  return readdirSync(hookInputs).filter((name) => name.endsWith(".pids")).map((name) => join(hookInputs, name));
}

export function rowsOfTurn(host: CodexHost, words: string, turnId: string): ShownRow[] {
  return host.shown(words).filter(({ row }) =>
    row.payload.internal_chat_message_metadata_passthrough?.turn_id === turnId);
}

/** Starts the packed plugin on the pinned Codex, with each real hook's input copied to a file. */
export function openWithCapturedHooks(
  scenarios: CodexScenarios,
  host: CodexHost,
  log: string,
  facts: Json
): Promise<OpenedHost> {
  return asSetup(open(scenarios, host, log, facts));
}

async function open(
  scenarios: CodexScenarios,
  host: CodexHost,
  log: string,
  facts: Json
): Promise<OpenedHost> {
  const pack = scenarios.install.head;
  if (!pack.namesProofVariable)
    throw new Refusal("The selected Codex plugin must retain the held/events proof instrumentation");
  await host.installPlugin(pack, "first");
  const hookInputs = await captureHookInput(host, pack.version, log);
  await host.start(pack);
  const engine = inspect(host.engine());
  premise(engine, "The real Codex engine is unavailable");
  const plugins = host.pluginProcesses();
  premise(plugins.length > 0, "No real plugin process is running");
  record(log, {
    at: Date.now(), phase: "pins", pack,
    cli: { version: scenarios.install.version, sha256: scenarios.install.sha256 },
    engine, plugins, codeMode: isCodeMode(), escapeEndsScripts: escapeEndsScripts(),
    modeConfig: codeModeConfig(), offeredTools: requireToolMode(host), ...facts,
  });
  writeFileSync(join(host.dir, "codex-config.toml"), readFileSync(join(host.codexHome, "config.toml")));
  return { host, engine, plugins, hookInputs, log };
}

/** Sends a person's message while the tool that `begin` asked for runs, and waits until the hook could take it. */
export async function sendDuringTool(
  scenarios: CodexScenarios,
  { host, hookInputs, log }: OpenedHost,
  run: HookRun,
  words: string,
  begin: () => Promise<string>
): Promise<SentDuringTool> {
  const before = new Set(hookPidFiles(hookInputs));
  const tool = await asSetup(begin());
  const floor = scenarios.relay.deliveries.length;
  run.id = (await asSetup(scenarios.relay.person(host.id, words, "steer"))).id;
  const delivery = await asSetup(scenarios.relay.delivery(host.id, words, floor));
  const inbox = join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread));
  watchFinishedNotes(inbox, log);
  const waiting = await reached("the actual marked message in the waiting inbox", () => {
    const matches = files(join(inbox, "waiting")).filter(({ raw }) => raw.includes(run.id) && raw.includes(words));
    assert(matches.length <= 1, "More than one waiting inbox file holds the message");
    return matches[0];
  }, 8_000);
  const entry = waiting.path.slice(waiting.path.lastIndexOf("/") + 1);
  record(log, { at: Date.now(), phase: "waiting", tool, waiting });
  return {
    tool, words, id: run.id, floor, delivery, inbox, entry, waiting,
    takenPath: join(inbox, "taken", entry), before,
  };
}

/** Stops the hook of the tool with SIGSTOP right after its take, and gives the input that binds it to that tool. */
async function catchTheTake(
  { host, engine, hookInputs }: OpenedHost,
  sent: SentDuringTool,
  run: HookRun
): Promise<Omit<TakenHook, "note" | "evidence"> & { notes: TakeNote[] }> {
  const { tool, takenPath, before } = sent;
  const end = Date.now() + 15_000;
  let pidFile: { path: string; raw: string } | undefined;
  let stopped: ProcessInfo | undefined;
  let notes: TakeNote[] = [];
  while (Date.now() < end) {
    const candidates = hookPidFiles(hookInputs)
      .filter((path) => !before.has(path))
      .map((path) => ({ path, raw: readFileSync(path, "utf8") }))
      .filter(({ raw }) => /^\d+ \d+\n$/.test(raw));
    if (candidates.length > 1)
      throw new Refusal("More than one new captured PostToolUse PID; cannot bind the marked batch uniquely");
    if (candidates[0]) {
      pidFile = candidates[0];
      const pid = Number(pidFile.raw.trim().split(" ")[1]);
      if (Number(pidFile.raw.trim().split(" ")[0]) !== pid)
        throw new Refusal("The capture wrapper did not retain its PID for the original hook");
      const spinEnd = Date.now() + 2_000;
      while (!existsSync(takenPath) && Date.now() < spinEnd) {}
      if (!existsSync(takenPath))
        throw new Refusal("The exact hook PID did not make the marked take within the bounded 2-second spin");
      signal(pid, "SIGSTOP");
      // The hook saved its note before the take. The plugin removes it when it gives the message back, so it is read now.
      notes = takeNotes(sent);
      stopped = inspect(pid);
      if (!stopped)
        throw new Refusal("The original hook ended before the immediate post-take SIGSTOP; boundary missed");
      run.stopped = stopped;
      break;
    }
    if (existsSync(takenPath))
      throw new Refusal("The marked take happened before its exact captured PID could be selected");
    await Bun.sleep(1);
  }
  if (!stopped || !pidFile)
    throw new Refusal("No actual marked take was caught in the exact captured PostToolUse PID");
  const hook = stopped;
  await reached("the marked hook to be stopped", () => {
    const found = inspect(hook.pid);
    if (!found || found.started !== hook.started)
      throw new Refusal("The hook exited before SIGSTOP reached it; the boundary was missed");
    return found.state === "T" ? true : undefined;
  }, 1_000);
  const sameHooks = hookProcesses(host, engine.pid);
  premise(sameHooks.length === 1 && sameHooks[0]!.pid === hook.pid,
    "The stopped hook is not the unique live matching hook");
  const stdinPath = pidFile.path.replace(/\.pids$/, ".stdin");
  const input = JSON.parse(readFileSync(stdinPath, "utf8")) as Json;
  premise(input.session_id === host.thread, "Captured hook stdin names another Codex thread");
  premise(input.hook_event_name === "PostToolUse", "Captured stdin is not a PostToolUse hook");
  premise(host.rollouts().some(({ path }) => path === input.transcript_path),
    "Captured hook stdin names no actual rollout of this thread");
  premise(typeof input.turn_id === "string", "Captured hook stdin has no native turn id");
  premise(locatedRows(host).some(({ row }) =>
    row.payload?.type === "task_started" && row.payload.turn_id === input.turn_id
  ), "Captured hook turn id has no actual task_started rollout row");
  premise(JSON.stringify(input.tool_input ?? {}).includes(`finished-${tool}`),
    "Captured real hook stdin does not name the counted tool command");
  const toolRows = await requireToolOf(host, tool, input);
  return { hook, startedAt: statSync(pidFile.path).mtimeMs, input, stdinPath, toolRows, notes };
}

/** Stops the real hook of the tool with SIGSTOP right after it took the message, and before Codex has its output. */
export async function stopAtTheTake(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool,
  run: HookRun
): Promise<TakenHook> {
  const { host, log } = opened;
  const { tool, delivery, waiting, takenPath } = sent;
  const { notes, ...taken } = await asSetup(catchTheTake(opened, sent, run));
  const { hook, input, stdinPath, toolRows } = taken;
  const note = requireNoteOf(notes, hook, input);
  const state = sameProcess(hook) ? inspect(hook.pid)?.state : undefined;
  const finished = finishedNote(sent, note);
  record(log, {
    at: Date.now(), phase: "hook-stands-still-in-its-take", state: state ?? null, note, finished: finished ?? null,
  });
  premise(state === "T", "The original hook ended or resumed while it was read");
  premise(finished === undefined,
    "The hook had already written its whole output when it was stopped, so its end would not bring the message back at once");
  // A hook that stands still writes no note later, so whatever gave the message meanwhile is a finding about the plugin.
  requireGivenByTheHookAlone(opened, sent);
  const { rows, completions } = messageState(scenarios, opened, sent);
  assert.equal(rows.length, 0,
    "The message was given while the process of the hook that took it still ran");
  assert.equal(completions.length, 0,
    "The message was recorded as handled while no row showed it");
  scenarios.relay.assertHeld(delivery);
  assert(existsSync(takenPath), "The plugin took the message away from its hook while the hook still ran");
  premise(readFileSync(takenPath, "utf8") === waiting.raw, "The actual taken batch differs from the waiting message");
  const evidence = {
    ...processEvidence(hook), stdinBytesCaptured: true, stdinPath, stdinRaw: readFileSync(stdinPath, "utf8"),
  };
  record(log, { at: Date.now(), phase: "hook-blocked-after-real-take", tool, toolRows, hook: evidence, takenPath, waiting });
  writeFileSync(join(host.dir, "blocked-hook-inbox.json"), JSON.stringify(inboxFiles(host), null, 2));
  writeFileSync(join(host.dir, "blocked-hook-records.json"), JSON.stringify(host.records(), null, 2));
  return { ...taken, note, evidence };
}

/** The notes of a take by a hook that nobody stops, read before the plugin settles the message and removes them. */
async function notesOfANaturalTake(sent: SentDuringTool): Promise<TakeNote[]> {
  for (const end = Date.now() + 30_000; Date.now() < end; await Bun.sleep(5)) {
    const notes = takeNotes(sent);
    if (notes.length > 0) return notes;
  }
  return [];
}

export function messageState(scenarios: CodexScenarios, { host }: OpenedHost, sent: SentDuringTool) {
  const answered = scenarios.relay.answered(host.id, sent.words, sent.floor);
  const completions = scenarios.completions(host, sent.delivery);
  const rows = host.shown(sent.words);
  assert(rows.length <= 1, `The message shows ${rows.length} times`);
  assert(completions.length <= 1, "The message has two completion records");
  assert(completions.length <= rows.length, "The completion record came before the message's rollout row");
  assert(!scenarios.relay.answers(sent.delivery).some(({ data }) => data === "nak"),
    "The original message was given up instead of recovered");
  if (answered) {
    assert.equal(completions.length, 1, "The relay was answered before the completion record");
    scenarios.relay.assertRecordedFirst(answered, completions[0]!.id);
  }
  return { completions, rows, answered };
}

export async function observeMessageWork<T>(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool,
  work: Promise<T>
): Promise<T> {
  const state: { result?: { value: T } | { error: unknown } } = {};
  void work.then(
    (value) => { state.result = { value }; },
    (error: unknown) => { state.result = { error }; }
  );
  while (state.result === undefined) {
    requireAlive(opened.host, opened.engine, opened.plugins);
    messageState(scenarios, opened, sent);
    await Bun.sleep(50);
  }
  messageState(scenarios, opened, sent);
  if ("error" in state.result) throw state.result.error;
  return state.result.value;
}

async function settledOnce(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool,
  ownHook: boolean
): Promise<ShownRow> {
  let settledAt: number | undefined;
  for (const end = Date.now() + OBSERVE_MS; ; await Bun.sleep(100)) {
    requireAlive(opened.host, opened.engine, opened.plugins);
    const { rows, completions, answered } = messageState(scenarios, opened, sent);
    if (ownHook) requireGivenByTheHookAlone(opened, sent);
    if (rows[0] && completions[0] && answered) {
      settledAt ??= Date.now();
      if (Date.now() - settledAt >= QUIET_MS && turnEnded(opened.host.rollouts(), opened.host.thread))
        return rows[0];
    } else settledAt = undefined;
    if (Date.now() >= end)
      throw new DeadlineError("the message to show exactly once, complete and settle", OBSERVE_MS,
        `${rows.length} rows, ${completions.length} completions, ${answered ? "an" : "no"} answer`);
  }
}

/** A waiting message as it was before a hook gave it back, which marks that it may be a repeat. */
function withoutRepeatMark(raw: string | undefined): string | undefined {
  if (raw === undefined) return undefined;
  const { mayBeRepeat, ...item } = JSON.parse(raw) as Json;
  return mayBeRepeat === undefined || mayBeRepeat === true ? JSON.stringify(item) : raw;
}

export async function codexDroppedHook(scenarios: CodexScenarios, dir: string): Promise<void> {
  mkdirSync(dir, { recursive: true });
  const ending = process.env.HOST_RECORDS_DROPPED_HOOK_END ?? "escape";
  if (ending !== "escape" && ending !== "kill")
    throw new Refusal("HOST_RECORDS_DROPPED_HOOK_END must be escape or kill");
  if (!escapeEndsScripts())
    throw new Refusal("Without code_mode_interrupt Escape drops no hook of a script; handled/code-mode-escape asks that question");
  const natural = process.env.HOST_RECORDS_DROPPED_HOOK_CONTROL === "1";
  let heldTool: string | undefined;
  const log = join(dir, "dropped-hook.jsonl");
  const host = scenarios.host(dir, "no-daemon");
  const words = marker("codex-dropped-hook");
  const run: HookRun = { id: "" };
  let failed = true;
  let outcome = "preconditions not reached";
  const inboxWatches: FSWatcher[] = [];
  try {
    const opened = await openWithCapturedHooks(scenarios, host, log, {
      oldDSource: OLD_D_SOURCE, activePack: "head", ending, natural,
      suppliedProvenance: process.env.HOST_RECORDS_DROPPED_HOOK_PROVENANCE,
      negativeControl: "HOST_RECORDS_DROPPED_HOOK_CONTROL=1 leaves the same real hook untouched and requires one total row/completion through a quiet window and a later tool turn",
    });
    const { engine, plugins, hookInputs } = opened;
    const sent = await sendDuringTool(scenarios, opened, run, words, async () => {
      const tool = await scenarios.busyWithTool(host, 8);
      if (!natural && ending === "kill") {
        heldTool = tool;
        scenarios.model.hold(tool);
      }
      return tool;
    });
    const { tool, id, delivery, inbox, entry, waiting, takenPath, before } = sent;
    if (natural) {
      const notes = await observeMessageWork(scenarios, opened, sent, notesOfANaturalTake(sent));
      const shown = await settledOnce(scenarios, opened, sent, true);
      assert.equal(shown.route, "hook", "The natural control did not use the genuine PostToolUse context");
      const inputs = files(hookInputs).filter(({ path, raw }) =>
        path.endsWith(".stdin") && !before.has(path.replace(/\.stdin$/, ".pids")) &&
        raw.includes(`finished-${tool}`));
      premise(inputs.length === 1, "The natural control has no unique captured stdin for its counted tool");
      const controlInput = JSON.parse(inputs[0]!.raw) as Json;
      premise(controlInput.session_id === host.thread && controlInput.hook_event_name === "PostToolUse" &&
        controlInput.transcript_path === shown.rollout.path && typeof controlInput.turn_id === "string",
        "The natural control's captured stdin is not that of a PostToolUse hook in the turn's own rollout");
      const toolRows = await requireToolOf(host, tool, controlInput);
      assert.equal(rowsOfTurn(host, words, controlInput.turn_id).length, 1,
        "The natural control's row is not in the turn of its hook");
      const note = requireNoteOf(notes, { pid: Number(/\/hook-(\d+)\.stdin$/.exec(inputs[0]!.path)?.[1]) }, controlInput);
      const finished = finishedNote(sent, note);
      assert.equal(typeof finished?.at, "number", "The hook gave its message and left no \"finished\" note");
      const later = await observeMessageWork(scenarios, opened, sent, asSetup(scenarios.busyWithTool(host, 1)));
      await observeMessageWork(scenarios, opened, sent, asSetup(host.idle()));
      premise(locatedRows(host).filter(({ row }) => isAskedRow(row, later)).length === 1,
        "The natural control's later prompt did not run one genuine tool");
      const after = await settledOnce(scenarios, opened, sent, true);
      assert.equal(after.rollout.path, shown.rollout.path, "The natural control's message moved to another rollout");
      assert.equal(after.start, shown.start, "The natural control's message appeared again after a later tool turn");
      record(log, {
        at: Date.now(), phase: "natural-control-real-hook-input", controlInput, toolRows,
        shown: { ...shown, rollout: shown.rollout.path }, note, finished, later,
        total: messageState(scenarios, opened, sent).rows.length,
      });
      await asSetup(capture(scenarios, host, "natural-not-dropped-control", words, id, { tool, note, finished, later }));
      outcome = "natural control: one total hook row/completion through quiet windows and a later genuine tool turn";
      failed = false;
      return;
    }
    const taken = await stopAtTheTake(scenarios, opened, sent, run);
    const { hook, input, stdinPath } = taken;
    const heldSince = Date.now();
    let heldLooks = 0;
    for (; ; await Bun.sleep(50)) {
      premise(sameProcess(hook) && inspect(hook.pid)?.state === "T",
        "The original hook ended or resumed before the held observation finished");
      premise(finishedNote(sent, taken.note) === undefined, "The stopped hook acquired a finished note");
      requireAlive(host, engine, plugins);
      const state = messageState(scenarios, opened, sent);
      requireGivenByTheHookAlone(opened, sent);
      assert.equal(state.rows.length, 0, "The message was given while the process of the hook that took it still ran");
      scenarios.relay.assertHeld(delivery);
      assert(existsSync(takenPath), "The plugin took the message away from its hook while the hook still ran");
      heldLooks += 1;
      if (Date.now() - heldSince >= HELD_MS && heldLooks >= 2) break;
    }
    assert(heldLooks >= 2, "The held hook was checked fewer than twice");
    record(log, {
      at: Date.now(), phase: "hook-held-for-several-looks", heldLooks, heldMs: Date.now() - heldSince,
      sweepMs: 250, state: inspect(hook.pid)?.state, finished: finishedNote(sent, taken.note) ?? null,
    });
    const droppedQueuedIds = new Set(host.records().filter((row) => row.kind === "queued-input").map((row) => row.id));
    const recoveryTakes: Json[] = [];
    let returnedToWaitingAt: number | undefined;
    for (const directory of ["waiting", "taken"]) {
      inboxWatches.push(watch(join(inbox, directory), (event, filename) => {
        if (event !== "rename" || filename?.toString() !== entry) return;
        try {
          const state = { at: Date.now(), directory, waiting: existsSync(waiting.path), taken: existsSync(takenPath) };
          if (state.waiting && withoutRepeatMark(readFileSync(waiting.path, "utf8")) === waiting.raw)
            returnedToWaitingAt ??= state.at;
          if (directory === "taken" && returnedToWaitingAt !== undefined && state.taken && !state.waiting &&
              readFileSync(takenPath, "utf8") === waiting.raw)
            recoveryTakes.push(state);
          record(log, { phase: "actual-inbox-rename", ...state });
        } catch (error) {
          record(log, { at: Date.now(), phase: "inbox-observation-race", error: String(error) });
        }
      }));
    }
    const turnEnd = () => locatedRows(host).find(({ row }) =>
      ["task_complete", "turn_aborted"].includes(row.payload?.type) && row.payload.turn_id === input.turn_id);
    if (heldTool) premise(turnEnd() === undefined, "The original turn ended before the child-only kill");
    if (ending === "kill") {
      const killAt = Date.now();
      premise(killAt - taken.startedAt >= 0 && killAt - taken.startedAt < HOOK_ENDS_BY_MS,
        "The stopped hook is too near its native 10-second timeout to qualify the child-only kill");
      premise(sameProcess(hook) && inspect(hook.pid)?.state === "T",
        "The original hook ended or resumed before the child-only SIGKILL");
      process.kill(hook.pid, "SIGKILL");
      record(log, {
        at: killAt, phase: "original-hook-child-only-sigkill", target: hook.pid,
        targetsProcessGroup: false, escapeSent: false, heldTool: heldTool ?? null,
        elapsedFromPidFileMs: killAt - taken.startedAt, hook: taken.evidence,
      });
    } else {
      await observeMessageWork(scenarios, opened, sent, asSetup(host.interrupt()));
      premise(turnEnd()?.row.payload.type === "turn_aborted",
        "Native Escape produced no durable turn_aborted row for the captured hook's turn");
    }
    await reached("the original hook process to end after the drop", () => {
      messageState(scenarios, opened, sent);
      return sameProcess(hook) ? undefined : true;
    }, 5_000);
    const hookEndedAt = Date.now();
    run.stopped = undefined;
    const finished = finishedNote(sent, taken.note);
    record(log, {
      at: hookEndedAt, phase: "original-direct-child-hook-ended", ending, hook: taken.evidence,
      ageMs: hookEndedAt - taken.startedAt, note: taken.note, finished: finished ?? null,
      hookDead: !sameProcess(hook), originalTurnEnded: turnEnd() ?? null,
    });
    premise(hookEndedAt - taken.startedAt < HOOK_ENDS_BY_MS,
      "The hook ended so late that Codex's native 10-second limit can have ended it");
    premise(finished === undefined, "The ended hook left its finished note, so immediate recovery is not this run's premise");
    outcome = "hook proven dead without its finished note; awaiting autonomous recovery before any prompt";
    let recovery: Json | undefined;
    for (; ; await Bun.sleep(50)) {
      requireAlive(host, engine, plugins);
      const { rows } = messageState(scenarios, opened, sent);
      if (heldTool) premise(turnEnd() === undefined,
        "The original turn ended before autonomous no-note recovery was observed");
      const waitingNow = withoutRepeatMark(present(waiting.path)) === waiting.raw;
      if (waitingNow) returnedToWaitingAt ??= Date.now();
      const newQueued = host.records().filter((row) => row.kind === "queued-input" &&
        !droppedQueuedIds.has(row.id) && JSON.stringify(row.payload).includes(id));
      const queueRuns = host.queues.of(words);
      const recoveredAt = Date.now();
      if (recoveredAt - hookEndedAt >= RECOVER_MS)
        throw new DeadlineError(
          "autonomous no-note recovery after the hook was proven dead, before any next prompt",
          RECOVER_MS, `hookDead=${!sameProcess(hook)}, finished=false, turnLive=${turnEnd() === undefined}, returnedToWaiting=${returnedToWaitingAt !== undefined}`);
      const given = newQueued.length > 0 || queueRuns.length > 0 || rows.length > 0;
      if (given || (ending === "kill" && returnedToWaitingAt !== undefined)) {
        recovery = {
          returnedToWaitingAt: returnedToWaitingAt ?? null, waitingNow, newQueued, queueRuns,
          rows: rows.map(({ rollout, ...row }) => ({ ...row, rollout: rollout.path })),
          recoveryTakes, turnEnd: turnEnd() ?? null,
        };
        break;
      }
    }
    record(log, {
      at: Date.now(), phase: "autonomous-no-note-recovery", afterHookEndMs: Date.now() - hookEndedAt,
      boundMs: RECOVER_MS, nextPromptSent: false, heldTool: heldTool ?? null, ...recovery,
    });
    if (heldTool) scenarios.model.release(heldTool);
    const stoppedTurnEnd = await observeMessageWork(scenarios, opened, sent,
      reached("the original tool turn's durable ending", () => turnEnd(), OBSERVE_MS));
    if (ending === "kill") {
      premise(stoppedTurnEnd.row.payload.type === "task_complete",
        "The child-only SIGKILL aborted the original tool turn");
      const continuedTool = locatedRows(host).find(({ path, row, start }) =>
        path === stoppedTurnEnd.path && isAnsweredRow(row, tool) &&
        row.payload.internal_chat_message_metadata_passthrough?.turn_id === input.turn_id &&
        start < stoppedTurnEnd.start);
      premise(continuedTool, "The child-only kill has no real tool result before its natural turn end");
      const output = rowOutput(continuedTool.row);
      premise(!isCodeMode() || output.startsWith("Script completed"),
        `The killed hook's code-mode script did not complete: ${output.slice(0, 200)}`);
      const screen = await observeMessageWork(scenarios, opened, sent, asSetup(host.screen()));
      premise(!/(?:hook[^\n]*(?:timed out|timeout)|(?:timed out|timeout)[^\n]*hook)/i.test(screen),
        "Codex reported its native hook timeout during the child-only kill variant");
      record(log, { at: Date.now(), phase: "kill-original-turn-continued-naturally",
        stoppedTurnEnd, continuedTool, screen, escapeSent: false });
    }
    if (ending === "kill") {
      outcome = "the returned message must show autonomously before any next prompt";
      const autonomous = await observeMessageWork(scenarios, opened, sent, until(
        "the returned message to show by itself, before any next prompt",
        () => messageState(scenarios, opened, sent).rows[0], 60_000));
      record(log, {
        at: Date.now(), phase: "autonomous-message-row-before-next-prompt", nextPromptSent: false,
        shown: { ...autonomous, rollout: autonomous.rollout.path },
      });
    }
    await observeMessageWork(scenarios, opened, sent, asSetup(host.idle()));
    const opportunity = await observeMessageWork(scenarios, opened, sent, asSetup(scenarios.busyWithTool(host, 1)));
    await observeMessageWork(scenarios, opened, sent, asSetup(host.idle()));
    premise(locatedRows(host).filter(({ row }) => isAskedRow(row, opportunity)).length === 1,
      "The later actual prompt did not execute exactly one genuine tool call");
    outcome = "autonomous recovery established before the later tool prompt; observing one durable result";
    const shown = await settledOnce(scenarios, opened, sent, false);
    const newQueued = host.records().filter((row) => row.kind === "queued-input" &&
      !droppedQueuedIds.has(row.id) && JSON.stringify(row.payload).includes(id));
    const queueRuns = host.queues.of(words);
    const recoveryHooks = files(hookInputs).filter(({ path, raw }) => {
      if (!path.endsWith(".stdin") || path === stdinPath) return false;
      try {
        const later = JSON.parse(raw) as Json;
        return later.session_id === host.thread && later.hook_event_name === "PostToolUse" &&
          later.transcript_path === shown.rollout.path &&
          later.turn_id === shown.row.payload.internal_chat_message_metadata_passthrough?.turn_id;
      } catch { return false; }
    });
    assert(newQueued.length > 0 || queueRuns.length > 0 ||
      (recoveryTakes.length > 0 && recoveryHooks.length > 0),
      "The recovered row has no actual queue/queued-input or second hook take evidence");
    record(log, {
      at: Date.now(), phase: "recovered-once", opportunity, stoppedTurnEnd, newQueued, queueRuns,
      recoveryTakes, recoveryHooks, shown: { ...shown, rollout: shown.rollout.path },
      originalHookTurn: input.turn_id, shownTurn: shown.row.payload.internal_chat_message_metadata_passthrough?.turn_id,
    });
    outcome = "autonomous no-note recovery, exactly one total row/completion and durable relay answer";
    failed = false;
  } catch (error) {
    record(log, { at: Date.now(), phase: "failure", outcome, error: String(error) });
    throw error;
  } finally {
    for (const watcher of inboxWatches) watcher.close();
    if (heldTool) scenarios.model.release(heldTool);
    if (run.stopped && sameProcess(run.stopped)) signal(run.stopped.pid, "SIGCONT");
    record(log, { at: Date.now(), phase: "outcome", failed, outcome });
    if (run.id !== "") {
      try { await capture(scenarios, host, failed ? "failed" : "recovered", words, run.id, { outcome }); }
      catch (error) { record(log, { at: Date.now(), phase: "capture-failure", error: String(error) }); }
    } else if (host.active) {
      try { await host.capture("failed-before-message"); }
      catch (error) { record(log, { at: Date.now(), phase: "capture-failure", error: String(error) }); }
    }
  }
}
