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
import { turnEnded } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { DeadlineError, type Json, Process, present, Refusal, record } from "./host-records-runtime";

const OLD_D_SOURCE = "dec5ec719e74cee2dbc16d58b82b62f3326f426a";
/** Codex ends a hook after 10 seconds, so one that ends later than this can have met that limit. */
export const HOOK_ENDS_BY_MS = 9_000;
const OBSERVE_MS = 120_000;
const QUIET_MS = 15_000;
/** How long the run looks for a second copy before anybody types, which it records and does not demand. */
const IDLE_MS = 15_000;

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

/** The last note of a hook, `{ at }`, which it saves after its whole output and which stays. */
export function finishedNote({ inbox }: SentDuringTool, { id }: TakeNote): Json | undefined {
  const raw = present(join(inbox, "finished", `${id}.json`));
  return raw === "" ? undefined : (JSON.parse(raw) as Json);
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

export function rowsOfTurn(host: CodexHost, words: string, turnId: string): ReturnType<CodexHost["shown"]> {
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
  const { tool, words, delivery, waiting, takenPath } = sent;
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
  assert.equal(host.shown(words).length, 0,
    "The message was given while the process of the hook that took it still ran");
  assert.equal(scenarios.completions(host, delivery).length, 0,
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

/**
 * One row in the turn of the hook that was ended shows no recovery in a later turn, whatever way it came: Codex can have
 * kept the output, and after a kill the plugin may give the message again before that turn ends. So one such row refuses
 * the run. A second copy still fails it.
 */
async function requireNoneInTheTurn(host: CodexHost, log: string, words: string, turnId: string): Promise<void> {
  const requireNoSecond = (): void =>
    assert(host.shown(words).length <= 1, "The message of the dropped hook shows more than once");
  requireNoSecond();
  const [row] = rowsOfTurn(host, words, turnId);
  if (row === undefined) return;
  record(log, {
    at: Date.now(), phase: "shown-in-the-turn-of-the-ended-hook", route: row.route,
    row: { ...row, rollout: row.rollout.path },
  });
  for (const end = Date.now() + QUIET_MS; Date.now() < end; await Bun.sleep(100)) requireNoSecond();
  throw new Refusal(`The message shows once, by the ${row.route} route, in the turn of the hook that was ended, so this run shows no recovery in a later turn`);
}

export async function codexDroppedHook(scenarios: CodexScenarios, dir: string): Promise<void> {
  mkdirSync(dir, { recursive: true });
  const ending = process.env.HOST_RECORDS_DROPPED_HOOK_END ?? "escape";
  if (ending !== "escape" && ending !== "kill")
    throw new Refusal("HOST_RECORDS_DROPPED_HOOK_END must be escape or kill");
  if (!escapeEndsScripts())
    throw new Refusal("Without code_mode_interrupt Escape drops no hook of a script; handled/code-mode-escape asks that question");
  const log = join(dir, "dropped-hook.jsonl");
  const host = scenarios.host(dir, "no-daemon");
  const words = marker("codex-dropped-hook");
  const run: HookRun = { id: "" };
  let failed = true;
  let outcome = "preconditions not reached";
  const inboxWatches: FSWatcher[] = [];
  try {
    const opened = await openWithCapturedHooks(scenarios, host, log, {
      oldDSource: OLD_D_SOURCE, activePack: "head", ending,
      suppliedProvenance: process.env.HOST_RECORDS_DROPPED_HOOK_PROVENANCE,
      negativeControl: "Same passive stdin wrapper and original real PostToolUse hook, without SIGSTOP/Escape/SIGKILL: exactly one eligible hook rollout row, completion and durable relay done. HOST_RECORDS_DROPPED_HOOK_CONTROL=1 selects it, in the same mode.",
      hypothesis: "A hook-only take with no queued-input may stay pending in isLost; outcome is determined only from this run.",
    });
    const { engine, plugins, hookInputs } = opened;
    const sent = await sendDuringTool(scenarios, opened, run, words, () => scenarios.busyWithTool(host, 8));
    const { tool, id, floor, delivery, inbox, entry, waiting, takenPath, before } = sent;
    if (process.env.HOST_RECORDS_DROPPED_HOOK_CONTROL === "1") {
      const notes = await notesOfANaturalTake(sent);
      await scenarios.shown(host, words);
      const completed = await scenarios.committed(host, delivery);
      scenarios.relay.assertRecordedFirst(await scenarios.relay.settled(host.id, words, floor), completed.id);
      await asSetup(host.idle());
      const [shown] = host.shown(words);
      assert.equal(shown?.route, "hook", "The natural control did not use the genuine PostToolUse context");
      requireAlive(host, engine, plugins);
      const inputs = files(hookInputs).filter(({ path, raw }) =>
        path.endsWith(".stdin") && !before.has(path.replace(/\.stdin$/, ".pids")) &&
        raw.includes(`finished-${tool}`)
      );
      premise(inputs.length === 1, "The natural control has no unique captured stdin for its counted tool");
      const controlInput = JSON.parse(inputs[0]!.raw) as Json;
      premise(controlInput.session_id === host.thread && controlInput.hook_event_name === "PostToolUse" &&
        controlInput.transcript_path === shown!.rollout.path && typeof controlInput.turn_id === "string",
        "The natural control's captured stdin is not that of a PostToolUse hook in the turn's own rollout");
      const toolRows = await requireToolOf(host, tool, controlInput);
      assert.equal(rowsOfTurn(host, words, controlInput.turn_id).length, 1,
        "The natural control's row is not in the turn of its hook");
      const note = requireNoteOf(notes, { pid: Number(/\/hook-(\d+)\.stdin$/.exec(inputs[0]!.path)?.[1]) }, controlInput);
      const finished = finishedNote(sent, note);
      record(log, {
        at: Date.now(), phase: "natural-control-real-hook-input", input: inputs[0], controlInput, toolRows,
        answer: locatedRows(host).find(({ row }) => isAnsweredRow(row, tool)),
        shown: { ...shown!, rollout: shown!.rollout.path }, note, finished: finished ?? null,
      });
      await asSetup(capture(scenarios, host, "natural-not-dropped-control", words, id, { tool, note, finished }));
      assert.equal(typeof finished?.at, "number", "The hook gave its message and left no \"finished\" note");
      outcome = "natural control: same captured-input hook showed once, completed and settled without a drop";
      failed = false;
      return;
    }
    const taken = await stopAtTheTake(scenarios, opened, sent, run);
    const { hook, input, stdinPath } = taken;
    outcome = "actual marked hook take caught; native Escape drop not yet established";
    const droppedQueuedIds = new Set(host.records().filter((row) => row.kind === "queued-input").map((row) => row.id));
    const recoveryTakes: Json[] = [];
    let returnedToWaiting = false;
    for (const directory of ["waiting", "taken"]) {
      inboxWatches.push(watch(join(inbox, directory), (event, filename) => {
        if (event !== "rename" || filename?.toString() !== entry) return;
        try {
          const state = {
            at: Date.now(), directory, event,
            waiting: existsSync(waiting.path), taken: existsSync(takenPath),
          };
          if (state.waiting && readFileSync(waiting.path, "utf8") === waiting.raw)
            returnedToWaiting = true;
          if (directory === "taken" && returnedToWaiting && state.taken && !state.waiting &&
              readFileSync(takenPath, "utf8") === waiting.raw)
            recoveryTakes.push(state);
          record(log, { phase: "actual-inbox-rename", ...state });
        } catch (error) {
          record(log, { at: Date.now(), phase: "inbox-observation-race", error: String(error) });
        }
      }));
    }
    const abortedRows = () => locatedRows(host).filter(({ row }) => row.payload?.type === "turn_aborted");
    if (ending === "kill") {
      const killAt = Date.now();
      if (killAt - taken.startedAt < 0 || killAt - taken.startedAt >= HOOK_ENDS_BY_MS)
        throw new Refusal("The stopped hook's age is unavailable or too near its native 10-second timeout to qualify the child-only kill");
      premise(sameProcess(hook) && inspect(hook.pid)?.state === "T",
        "The original hook ended or resumed before the child-only SIGKILL");
      outcome = "child-only SIGKILL issued after real take; awaiting the original tool turn's natural completion";
      process.kill(hook.pid, "SIGKILL");
      record(log, {
        at: killAt, phase: "original-hook-child-only-sigkill", signal: "SIGKILL",
        target: hook.pid, targetsProcessGroup: false, escapeSent: false,
        pidFileWrittenAt: taken.startedAt, elapsedFromPidFileMs: killAt - taken.startedAt,
        hook: taken.evidence, engine: inspect(engine.pid), plugins: host.pluginProcesses(),
      });
    } else {
      const abortedBefore = abortedRows().length;
      await asSetup(host.interrupt());
      const aborted = abortedRows();
      premise(aborted.length > abortedBefore, "Native Escape produced no durable turn_aborted row");
      requireAlive(host, engine, plugins);
      premise(aborted.slice(abortedBefore).some(({ row }) => row.payload.turn_id === input.turn_id),
        "Native Escape aborted another turn, not the turn from the captured real hook stdin");
    }
    // The hook stands still, so only a signal can end it: the one above, or the one Codex sends at an Escape.
    await reached(
      ending === "kill" ? "the killed hook to end" : "Codex to end the hook of the turn that Escape aborted",
      () => (sameProcess(hook) ? undefined : true), 5_000);
    const hookEndedAt = Date.now();
    run.stopped = undefined;
    const finished = finishedNote(sent, taken.note);
    record(log, {
      at: hookEndedAt, phase: "original-direct-child-hook-ended", ending, hook: taken.evidence,
      ageMs: hookEndedAt - taken.startedAt, sentSigcont: false, note: taken.note, finished: finished ?? null,
      exitStatus: "not observed; the original PID ended or was reaped, and exec leaves no wrapper exit-status result",
    });
    premise(hookEndedAt - taken.startedAt < HOOK_ENDS_BY_MS,
      "The hook ended so late that Codex's own limit of 10 seconds can have ended it");
    premise(finished === undefined,
      "The hook wrote its whole output before it ended, so the message need not come back at once");
    await requireNoneInTheTurn(host, log, words, input.turn_id);
    const stoppedTurnEnd = await reached("the original tool turn's durable ending", () => {
      const rows = locatedRows(host);
      const aborted = rows.filter(({ row }) => row.payload?.type === "turn_aborted" &&
        row.payload.turn_id === input.turn_id);
      if (ending === "kill" && aborted.length > 0) {
        outcome = "child-only SIGKILL run aborted the stopped tool turn; no natural-continuation proof";
        record(log, { at: Date.now(), phase: "kill-turn-aborted", aborted });
        throw new Refusal(outcome);
      }
      return rows.find(({ row }) => row.payload?.type === (ending === "kill" ? "task_complete" : "turn_aborted") &&
        row.payload.turn_id === input.turn_id);
    }, 120_000);
    outcome = ending === "kill"
      ? "the hook alone was killed and its turn ended naturally"
      : "native Escape aborted the actual hook turn and Codex ended the hook";
    record(log, {
      at: Date.now(), phase: "original-turn-ended-with-no-message-row", ending, stoppedTurnEnd,
      hook: inspect(hook.pid) ?? null,
      queuedInputs: host.records().filter((row) => row.kind === "queued-input" && JSON.stringify(row.payload).includes(id)),
    });
    await asSetup(host.idle());
    requireAlive(host, engine, plugins);
    await requireNoneInTheTurn(host, log, words, input.turn_id);
    if (ending === "kill") {
      const continuedTool = locatedRows(host).find(({ path, row, start, end }) =>
        path === stoppedTurnEnd.path && isAnsweredRow(row, tool) &&
        row.payload.internal_chat_message_metadata_passthrough?.turn_id === input.turn_id &&
        start < stoppedTurnEnd.start && end <= stoppedTurnEnd.start);
      premise(continuedTool, "The child-only kill has no real tool result in the naturally completed original turn");
      premise(!isCodeMode() || rowOutput(continuedTool.row).startsWith("Script completed"),
        `The script of the killed hook did not end by itself: ${rowOutput(continuedTool.row).slice(0, 200)}`);
      const screen = await asSetup(host.screen());
      if (/(?:hook[^\n]*(?:timed out|timeout)|(?:timed out|timeout)[^\n]*hook)/i.test(screen)) {
        outcome = "native hook timeout reported during child-only kill variant; no isolated-kill proof";
        record(log, { at: Date.now(), phase: "kill-timeout-reported", screen });
        throw new Refusal(outcome);
      }
      record(log, {
        at: Date.now(), phase: "kill-original-turn-continued-naturally", ending,
        stoppedTurnEnd, continuedTool, escapeSent: false,
        engine: inspect(engine.pid), plugins: host.pluginProcesses(), screen,
      });
    }
    outcome = "genuine hook output drop established; awaiting a later actual prompt and message fate";
    await asSetup(capture(scenarios, host, "drop-confirmed-after-turn-ended", words, id, { engine, ending, stoppedTurnEnd }));
    record(log, {
      at: Date.now(), phase: "drop-confirmed", tool, originalHook: taken.evidence,
      ending, stoppedTurnEnd,
      rowsRecoveredSinceDrop: host.shown(words).map(({ rollout, ...row }) => ({ ...row, rollout: rollout.path })),
    });
    while (host.shown(words).length === 0 && Date.now() - hookEndedAt < IDLE_MS) await Bun.sleep(100);
    record(log, {
      at: Date.now(), phase: "given-again-without-a-prompt",
      shown: host.shown(words).length, afterHookEndMs: Date.now() - hookEndedAt,
    });
    await asSetup(host.idle());
    const opportunity = await asSetup(scenarios.busyWithTool(host, 1));
    await asSetup(host.idle());
    const actualOpportunity = locatedRows(host).filter(({ row }) => isAskedRow(row, opportunity));
    premise(actualOpportunity.length === 1, "The later actual prompt did not execute exactly one real tool call");
    record(log, { at: Date.now(), phase: "later-real-prompt-ended", opportunity, actualOpportunity });
    await asSetup(capture(scenarios, host, "after-later-real-prompt", words, id, { opportunity }));
    outcome = "genuine hook output drop and later actual prompt ended; observing recovery or pending timeout";
    const deadline = Date.now() + OBSERVE_MS;
    let completeAt: number | undefined;
    let last = "";
    while (Date.now() < deadline) {
      requireAlive(host, engine, plugins);
      const rows = host.shown(words);
      const completions = scenarios.completions(host, delivery);
      assert(rows.length <= 1, "The recovered message appeared more than once");
      assert(completions.length <= 1, "The recovered message has duplicate completion records");
      if (rows[0]) {
        const shown = rows[0];
        await requireNoneInTheTurn(host, log, words, input.turn_id);
        const boundary = stoppedTurnEnd.path === shown.rollout.path ? stoppedTurnEnd : undefined;
        const laterTurn = shown.rollout.rows.findLast(({ row, start }) =>
          start < shown.start && row.payload?.type === "task_started"
        );
        if (!laterTurn)
          throw new Error("The recovered message row has no actual later task_started turn");
        assert(boundary && shown.start >= boundary.end && laterTurn &&
          laterTurn.start >= boundary.end && laterTurn.row.payload.turn_id !== input.turn_id,
        "The message row is not in a turn after the dropped hook's ended turn");
        assert.equal(shown.row.payload.internal_chat_message_metadata_passthrough?.turn_id,
          laterTurn.row.payload.turn_id,
          "The row still belongs to the original or another turn, not the later recovery turn");
        const newQueued = host.records().filter((row) => row.kind === "queued-input" &&
          !droppedQueuedIds.has(row.id) && JSON.stringify(row.payload).includes(id));
        const queueRuns = host.queues.of(words);
        const laterHookInputs = files(hookInputs).filter(({ path, raw }) => {
          if (!path.endsWith(".stdin") || path === stdinPath) return false;
          try {
            const later = JSON.parse(raw) as Json;
            return later.session_id === host.thread && later.hook_event_name === "PostToolUse" &&
              later.turn_id === laterTurn.row.payload.turn_id && later.transcript_path === shown.rollout.path;
          } catch { return false; }
        });
        assert(newQueued.length > 0 || queueRuns.length > 0 ||
          (recoveryTakes.length > 0 && laterHookInputs.length === 1),
        "The later row has no actual recovery queue/queued-input or second hook take evidence");
        if (!completeAt) record(log, {
          at: Date.now(), phase: "actual-later-turn-recovery",
          laterTurn, newQueued, queueRuns, recoveryTakes, laterHookInputs,
          row: { ...shown, rollout: shown.rollout.path },
        });
      }
      const answered = scenarios.relay.answered(host.id, words, floor);
      assert(!scenarios.relay.answers(delivery).some(({ data }) => data === "nak"), "The original message was given up instead of recovered");
      const now = JSON.stringify({ rows: rows.length, completions: completions.length, done: answered !== undefined, queueRuns: host.queues.of(words).length });
      if (now !== last) {
        record(log, { at: Date.now(), phase: "observed-fate", state: JSON.parse(now) });
        last = now;
      }
      if (rows.length === 1 && completions.length === 1 && answered) {
        scenarios.relay.assertRecordedFirst(answered, completions[0]!.id);
        completeAt ??= Date.now();
        if (Date.now() - completeAt >= QUIET_MS && turnEnded(host.rollouts(), host.thread)) {
          outcome = "shown exactly once, completed and durably answered after genuine hook output drop";
          failed = false;
          return;
        }
      } else completeAt = undefined;
      await Bun.sleep(100);
    }
    outcome = "pending timed-out failure after native turn end and a later actual prompt";
    throw new DeadlineError("the dropped hook's message to show exactly once, complete and settle", OBSERVE_MS, last);
  } catch (error) {
    record(log, { at: Date.now(), phase: "failure", outcome, error: String(error) });
    throw error;
  } finally {
    for (const watcher of inboxWatches) watcher.close();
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
