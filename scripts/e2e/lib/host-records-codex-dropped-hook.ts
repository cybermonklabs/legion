import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, type FSWatcher, mkdirSync, readdirSync, readFileSync, readlinkSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type CodexHost, marker } from "./host-records-codex-host";
import { inspect, type ProcessInfo, signal } from "./host-records-codex-process";
import { turnEnded } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { type Json, Process, Refusal, record, until } from "./host-records-runtime";

const OLD_D_SOURCE = "dec5ec719e74cee2dbc16d58b82b62f3326f426a";
const OBSERVE_MS = 120_000;
const QUIET_MS = 15_000;

async function captureHookInput(host: CodexHost, version: string): Promise<string> {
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
  record(join(host.dir, "dropped-hook.jsonl"), {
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
    const reply = await until(`passive-hook trust ${method}`, () => {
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

function files(directory: string): { path: string; raw: string }[] {
  if (!existsSync(directory)) return [];
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    return entry.isDirectory() ? files(path) : entry.isFile() ? [{ path, raw: readFileSync(path, "utf8") }] : [];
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

function sameProcess(found: ProcessInfo): boolean {
  return inspect(found.pid)?.started === found.started;
}

function inboxFiles(host: CodexHost): { path: string; raw: string }[] {
  return files(join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread)));
}

function requireUnqueued(host: CodexHost, id: string, words: string): void {
  if (host.records().some((row) => row.kind === "queued-input" && JSON.stringify(row.payload).includes(id)))
    throw new Refusal("The message already has a real queued-input record; this is not the hook-only gap");
  if (inboxFiles(host).some(({ path, raw }) => /\/(sent|queued)\//.test(path) && (raw.includes(id) || raw.includes(words))))
    throw new Refusal("The message already has a real sent/queued inbox entry; this is not the hook-only gap");
  if (host.queues.of(words).length !== 0)
    throw new Refusal("An actual codex queue subprocess already received the message");
}

function requireAlive(host: CodexHost, engine: ProcessInfo, plugins: readonly ProcessInfo[]): void {
  assert(sameProcess(engine), "The original Codex engine ended or was replaced");
  for (const plugin of plugins) assert(sameProcess(plugin), "An original plugin process ended or was replaced");
  assert.equal(host.generation, 1, "The fixture restarted or upgraded the host");
}

async function capture(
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

export async function codexDroppedHook(scenarios: CodexScenarios, dir: string): Promise<void> {
  mkdirSync(dir, { recursive: true });
  const pack = scenarios.install.head;
  if (!pack.namesProofVariable)
    throw new Refusal("The selected Codex plugin must retain the held/events proof instrumentation");
  const host = scenarios.host(dir, "no-daemon");
  const words = marker("codex-dropped-hook");
  let id = "";
  let stopped: ProcessInfo | undefined;
  let failed = true;
  let outcome = "preconditions not reached";
  const inboxWatches: FSWatcher[] = [];
  try {
    await host.installPlugin(pack, "first");
    const hookInputs = await captureHookInput(host, pack.version);
    await host.start(pack);
    const engine = inspect(host.engine());
    assert(engine, "The real Codex engine is unavailable");
    const plugins = host.pluginProcesses();
    assert(plugins.length > 0, "No real plugin process is running");
    record(join(dir, "dropped-hook.jsonl"), {
      at: Date.now(), phase: "pins", oldDSource: OLD_D_SOURCE,
      activePack: "head",
      suppliedProvenance: process.env.HOST_RECORDS_DROPPED_HOOK_PROVENANCE,
      pack, cli: { version: scenarios.install.version, sha256: scenarios.install.sha256 },
      engine, plugins,
      negativeControl: "Same passive stdin wrapper and original real PostToolUse hook, without SIGSTOP/Escape: exactly one eligible hook rollout row, completion and durable relay done. HOST_RECORDS_DROPPED_HOOK_CONTROL=1 selects it.",
      hypothesis: "A hook-only take with no queued-input may stay pending in isLost; outcome is determined only from this run.",
    });
    const beforeHooks = new Set(files(hookInputs).filter(({ path }) => path.endsWith(".pids")).map(({ path }) => path));
    const tool = await scenarios.busyWithTool(host, 8);
    const floor = scenarios.relay.deliveries.length;
    ({ id } = await scenarios.relay.person(host.id, words, "steer"));
    const delivery = await scenarios.relay.delivery(host.id, words, floor);
    const inbox = join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread));
    const waiting = await until("the actual marked message in the waiting inbox", () => {
      const matches = files(join(inbox, "waiting")).filter(({ raw }) => raw.includes(id) && raw.includes(words));
      assert(matches.length <= 1, "More than one waiting inbox file holds the message");
      return matches[0];
    }, 8_000);
    const entry = waiting.path.slice(waiting.path.lastIndexOf("/") + 1);
    const takenPath = join(inbox, "taken", entry);
    record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "waiting", tool, waiting });
    if (process.env.HOST_RECORDS_DROPPED_HOOK_CONTROL === "1") {
      await scenarios.shown(host, words);
      const completed = await scenarios.committed(host, delivery);
      scenarios.relay.assertRecordedFirst(await scenarios.relay.settled(host.id, words, floor), completed.id);
      await host.idle();
      const [shown] = host.shown(words);
      assert.equal(shown?.route, "hook", "The natural control did not use the genuine PostToolUse context");
      requireAlive(host, engine, plugins);
      const inputs = files(hookInputs).filter(({ path, raw }) =>
        path.endsWith(".stdin") && !beforeHooks.has(path.replace(/\.stdin$/, ".pids")) &&
        raw.includes(`finished-${tool}`)
      );
      assert.equal(inputs.length, 1, "The natural control has no unique captured stdin for its counted tool");
      const controlInput = JSON.parse(inputs[0]!.raw) as Json;
      assert.equal(controlInput.session_id, host.thread);
      assert.equal(controlInput.hook_event_name, "PostToolUse");
      assert.equal(controlInput.transcript_path, shown!.rollout.path);
      assert.equal(typeof controlInput.turn_id, "string");
      assert.equal(controlInput.tool_use_id, `call_${tool}`,
        "The natural control stdin does not name its actual counted tool call");
      record(join(dir, "dropped-hook.jsonl"), {
        at: Date.now(), phase: "natural-control-real-hook-input", input: inputs[0], controlInput,
      });
      await capture(scenarios, host, "natural-not-dropped-control", words, id, { tool });
      outcome = "natural control: same captured-input hook showed once, completed and settled without a drop";
      failed = false;
      return;
    }
    const end = Date.now() + 15_000;
    let selectedPidFile: { path: string; raw: string } | undefined;
    while (Date.now() < end) {
      const candidates = readdirSync(hookInputs)
        .map((name) => join(hookInputs, name))
        .filter((path) => path.endsWith(".pids") && !beforeHooks.has(path))
        .map((path) => ({ path, raw: readFileSync(path, "utf8") }))
        .filter(({ raw }) => /^\d+ \d+\n$/.test(raw));
      if (candidates.length > 1)
        throw new Refusal("More than one new captured PostToolUse PID; cannot bind the marked batch uniquely");
      if (candidates[0]) {
        selectedPidFile = candidates[0];
        const pid = Number(selectedPidFile.raw.trim().split(" ")[1]);
        if (Number(selectedPidFile.raw.trim().split(" ")[0]) !== pid)
          throw new Refusal("The capture wrapper did not retain its PID for the original hook");
        const spinEnd = Date.now() + 2_000;
        while (!existsSync(takenPath) && Date.now() < spinEnd) {}
        if (!existsSync(takenPath))
          throw new Refusal("The exact hook PID did not make the marked take within the bounded 2-second spin");
        signal(pid, "SIGSTOP");
        stopped = inspect(pid);
        if (!stopped)
          throw new Refusal("The original hook ended before the immediate post-take SIGSTOP; boundary missed");
        break;
      }
      if (existsSync(takenPath))
        throw new Refusal("The marked take happened before its exact captured PID could be selected");
      await Bun.sleep(1);
    }
    if (!stopped || !selectedPidFile)
      throw new Refusal("No actual marked take was caught in the exact captured PostToolUse PID");
    outcome = "actual marked hook take caught; native Escape drop not yet established";
    await until("the marked hook to be stopped", () => {
      const found = inspect(stopped!.pid);
      if (!found || found.started !== stopped!.started)
        throw new Refusal("The hook exited before SIGSTOP reached it; the boundary was missed");
      return found.state === "T" ? true : undefined;
    }, 1_000);
    const sameHooks = hookProcesses(host, engine.pid);
    assert.equal(sameHooks.length, 1, "The stopped hook is not the unique live matching hook");
    assert.equal(sameHooks[0]!.pid, stopped.pid);
    assert.equal(readFileSync(takenPath, "utf8"), waiting.raw, "The actual taken batch differs from the waiting message");
    assert(!existsSync(waiting.path), "The hook did not rename the marked waiting entry");
    const pidFiles = [selectedPidFile];
    const wrapperPid = Number(pidFiles[0]!.raw.trim().split(" ")[0]);
    const wrapper = inspect(wrapperPid);
    assert(wrapper && wrapper.pid === stopped.pid && wrapper.started === stopped.started,
      "The passive wrapper did not exec the original hook in the same direct-child PID");
    const stdinPath = pidFiles[0]!.path.replace(/\.pids$/, ".stdin");
    const stdinRaw = readFileSync(stdinPath, "utf8");
    const input = JSON.parse(stdinRaw) as Json;
    assert.equal(input.session_id, host.thread, "Captured hook stdin names another Codex thread");
    assert.equal(input.hook_event_name, "PostToolUse", "Captured stdin is not a PostToolUse hook");
    assert(host.rollouts().some(({ path }) => path === input.transcript_path),
      "Captured hook stdin names no actual rollout of this thread");
    assert.equal(typeof input.turn_id, "string", "Captured hook stdin has no native turn id");
    assert.equal(input.tool_use_id, `call_${tool}`,
      "Captured hook stdin names another actual tool call");
    assert(host.rollouts().flatMap(({ rows }) => rows).some(({ row }) =>
      row.payload?.type === "task_started" && row.payload.turn_id === input.turn_id
    ), "Captured hook turn id has no actual task_started rollout row");
    assert(JSON.stringify(input.tool_input ?? {}).includes(`finished-${tool}`),
      "Captured real hook stdin does not name the counted tool command");
    assert(host.rollouts().flatMap(({ rows }) => rows).some(({ row }) =>
      row.payload?.type === "function_call" && row.payload.call_id === `call_${tool}`
    ), "The marked batch has no actual counted tool call in the rollout");
    requireUnqueued(host, id, words);
    assert.equal(host.shown(words).length, 0, "The rollout already shows the message; Esc cannot prove a drop");
    assert.equal(scenarios.completions(host, delivery).length, 0, "The message completed before its context was dropped");
    scenarios.relay.assertHeld(delivery);
    const hookEvidence = { ...processEvidence(stopped), stdinBytesCaptured: true, stdinPath, stdinRaw };
    const wrapperEvidence = processEvidence(wrapper);
    record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "hook-blocked-after-real-take", tool, hook: hookEvidence, wrapper: wrapperEvidence, takenPath, waiting });
    writeFileSync(join(dir, "blocked-hook-inbox.json"), JSON.stringify(inboxFiles(host), null, 2));
    writeFileSync(join(dir, "blocked-hook-records.json"), JSON.stringify(host.records(), null, 2));
    assert.equal(inspect(stopped.pid)?.state, "T", "The genuine hook stopped being blocked before native Escape");
    requireUnqueued(host, id, words);
    assert.equal(host.shown(words).length, 0, "The message appeared while preparing native Escape");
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
          record(join(dir, "dropped-hook.jsonl"), { phase: "actual-inbox-rename", ...state });
        } catch (error) {
          record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "inbox-observation-race", error: String(error) });
        }
      }));
    }
    const abortedBefore = host.rollouts().flatMap(({ rows }) => rows).filter(({ row }) => row.payload?.type === "turn_aborted").length;
    await host.interrupt();
    const aborted = host.rollouts().flatMap(({ path, rows }) => rows.map((row) => ({ path, ...row }))).filter(({ row }) => row.payload?.type === "turn_aborted");
    assert(aborted.length > abortedBefore, "Native Escape produced no durable turn_aborted row");
    requireAlive(host, engine, plugins);
    assert(aborted.slice(abortedBefore).some(({ row }) => row.payload.turn_id === input.turn_id),
      "Native Escape aborted another turn, not the turn from the captured real hook stdin");
    assert.equal(host.shown(words).length, 0, "Escape did not drop the hook output: Codex retained the exact rollout line");
    outcome = "native Escape aborted the actual hook turn with no message row; awaiting original hook exit";
    record(join(dir, "dropped-hook.jsonl"), {
      at: Date.now(), phase: "native-turn-aborted-with-no-message-row",
      hook: inspect(stopped.pid), wrapper: inspect(wrapperPid),
      queuedInputs: host.records().filter((row) => row.kind === "queued-input" && JSON.stringify(row.payload).includes(id)),
      aborted: aborted.slice(abortedBefore),
    });
    if (sameProcess(stopped)) signal(stopped.pid, "SIGCONT");
    await until("the original taken hook process to end after native Escape", () => sameProcess(stopped!) ? undefined : true, 20_000);
    record(join(dir, "dropped-hook.jsonl"), {
      at: Date.now(), phase: "original-direct-child-hook-ended", hook: hookEvidence,
      wrapperBeforeExec: wrapperEvidence,
      originalAndWrapperPid: stopped.pid,
      exitStatus: "not observed; original PID ended or was reaped, and exec leaves no wrapper exit-status result",
    });
    stopped = undefined;
    await host.idle();
    requireAlive(host, engine, plugins);
    outcome = "genuine hook output drop established; awaiting a later actual prompt and message fate";
    await capture(scenarios, host, "drop-confirmed-after-turn-ended", words, id, { engine });
    record(join(dir, "dropped-hook.jsonl"), {
      at: Date.now(), phase: "drop-confirmed", tool, originalHook: hookEvidence,
      aborted: aborted.slice(abortedBefore),
      rowsRecoveredSinceAbort: host.shown(words).map(({ rollout, ...row }) => ({ ...row, rollout: rollout.path })),
    });
    const opportunity = await scenarios.busyWithTool(host, 1);
    await host.idle();
    const actualOpportunity = host.rollouts().flatMap(({ rows }) => rows).filter(({ row }) => row.payload?.type === "function_call" && row.payload.call_id === `call_${opportunity}`);
    assert.equal(actualOpportunity.length, 1, "The later actual prompt did not execute exactly one real tool call");
    record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "later-real-prompt-ended", opportunity, actualOpportunity });
    await capture(scenarios, host, "after-later-real-prompt", words, id, { opportunity });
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
        const abort = aborted.slice(abortedBefore).find(({ path, row }) =>
          path === shown.rollout.path && row.payload.turn_id === input.turn_id
        );
        const laterTurn = shown.rollout.rows.findLast(({ row, start }) =>
          start < shown.start && row.payload?.type === "task_started"
        );
        if (!laterTurn)
          throw new Error("The recovered message row has no actual later task_started turn");
        assert(abort && shown.start >= abort.end && laterTurn &&
          laterTurn.start >= abort.end && laterTurn.row.payload.turn_id !== input.turn_id,
        "The message row is not in a turn after the aborted hook turn; a late original hook line is not recovery");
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
        if (!completeAt) record(join(dir, "dropped-hook.jsonl"), {
          at: Date.now(), phase: "actual-later-turn-recovery",
          laterTurn, newQueued, queueRuns, recoveryTakes, laterHookInputs,
          row: { ...shown, rollout: shown.rollout.path },
        });
      }
      const answered = scenarios.relay.answered(host.id, words, floor);
      assert(!scenarios.relay.answers(delivery).some(({ data }) => data === "nak"), "The original message was given up instead of recovered");
      const now = JSON.stringify({ rows: rows.length, completions: completions.length, done: answered !== undefined, queueRuns: host.queues.of(words).length });
      if (now !== last) {
        record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "observed-fate", state: JSON.parse(now) });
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
    throw new Error(`Dropped-hook message did not show exactly once, complete and settle within ${OBSERVE_MS} ms; see captured actual records, inbox, rollout, events, queue runs, relay replies and Dispatch state`);
  } catch (error) {
    record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "failure", outcome, error: String(error) });
    throw error;
  } finally {
    for (const watcher of inboxWatches) watcher.close();
    if (stopped && sameProcess(stopped)) signal(stopped.pid, "SIGCONT");
    record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "outcome", failed, outcome });
    if (id !== "") {
      try { await capture(scenarios, host, failed ? "failed" : "recovered", words, id, { outcome }); }
      catch (error) { record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "capture-failure", error: String(error) }); }
    } else if (host.active) {
      try { await host.capture("failed-before-message"); }
      catch (error) { record(join(dir, "dropped-hook.jsonl"), { at: Date.now(), phase: "capture-failure", error: String(error) }); }
    }
  }
}
