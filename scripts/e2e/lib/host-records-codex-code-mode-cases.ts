import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import {
  type AfterFirstOutput,
  afterFirstOutput,
  asSetup,
  cellPrompt,
  escapeEndsScripts,
  isAnsweredRow,
  isAskedRow,
  isCodeMode,
  type LocatedRow,
  locatedRows,
  premise,
  reached,
  rowOutput,
  runningCell,
} from "./host-records-codex-code-mode";
import {
  capture,
  type HookRun,
  hookPidFiles,
  inboxFiles,
  type OpenedHost,
  openWithCapturedHooks,
  requireAlive,
  type SentDuringTool,
  sameProcess,
  sendDuringTool,
  stopAtTheTake,
  type TakenHook,
} from "./host-records-codex-dropped-hook";
import { marker } from "./host-records-codex-host";
import { inspect, owned, signal } from "./host-records-codex-process";
import { type ShownRow, turnEnded } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { type Json, Refusal, record } from "./host-records-runtime";

/** The message comes while a tool of this length runs, so the tool's hook starts before the script's first output. */
const TOOL_SECONDS = 8;
/** Codex ends a hook after 10 seconds, so the held one goes on before this age and must end before the next. */
const GOES_ON_BY_MS = 8_000;
const ENDS_BY_MS = 9_500;
/** How long the hook stands still after the step that could mislead the plugin. */
const HOLD_MS = 3_000;
const HOLD_AFTER_A_HOOK_MS = 1_000;
const FATE_MS = 120_000;
const QUIET_MS = 15_000;

const CASES: Readonly<Record<string, AfterFirstOutput>> = {
  /** The turn goes on, and another tool's own hook runs while the first still has the message. */
  "code-mode-first-output": "second-tool",
  /** The turn ends by itself, and the session is idle. */
  "code-mode-turn-end": "end-turn",
  /** Escape ends the turn, with `code_mode_interrupt` off, so that Codex leaves the tool and its hook running. */
  "code-mode-escape": "held",
};

/** Fails where the plugin gave the message by any other way than the hook that took it. */
function requireGivenByTheHookAlone(
  { host }: OpenedHost,
  { id, words, waiting }: SentDuringTool
): void {
  assert(!existsSync(waiting.path), "The plugin put the message back while its hook had it");
  const other = inboxFiles(host).filter(
    ({ path, raw }) =>
      /\/(?:waiting|sent|queued)\//.test(path) && (raw.includes(id) || raw.includes(words))
  );
  assert.deepEqual(
    other.map(({ path }) => path),
    [],
    "The plugin gave the message to another way while its hook had it"
  );
  assert.equal(host.queues.of(words).length, 0, "The plugin queued the message that its hook had");
  assert(
    !host
      .records()
      .some(({ kind, payload }) => kind === "queued-input" && JSON.stringify(payload).includes(id)),
    "The plugin recorded a queued input for the message that its hook had"
  );
}

/** The hook still stands still, and nobody has given, completed or answered the message meanwhile. */
function requireHeldAlone(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool,
  { hook }: TakenHook
): void {
  const { host, engine, plugins } = opened;
  premise(
    sameProcess(hook) && inspect(hook.pid)?.state === "T",
    "The hook ended or went on before this run let it, so no hook outlived the step in question"
  );
  requireAlive(host, engine, plugins);
  assert.equal(
    host.shown(sent.words).length,
    0,
    "The message was given while the process of the hook that took it still ran"
  );
  requireGivenByTheHookAlone(opened, sent);
  assert.equal(
    scenarios.completions(host, sent.delivery).length,
    0,
    "The message was recorded as handled while no row showed it"
  );
  scenarios.relay.assertHeld(sent.delivery);
}

async function stillHeldFor(ms: number, look: () => void): Promise<void> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(50)) look();
  look();
}

/** The one row of the message, once it is recorded, answered and has stayed the only one. */
async function shownOnce(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool
): Promise<ShownRow> {
  const { host, engine, plugins } = opened;
  let settledAt: number | undefined;
  for (const end = Date.now() + FATE_MS; ; await Bun.sleep(100)) {
    requireAlive(host, engine, plugins);
    const rows = host.shown(sent.words);
    const completions = scenarios.completions(host, sent.delivery);
    const answered = scenarios.relay.answered(host.id, sent.words, sent.floor);
    assert(rows.length <= 1, `The message shows ${rows.length} times`);
    assert(completions.length <= 1, "The message has two completion records");
    requireGivenByTheHookAlone(opened, sent);
    if (rows[0] && completions[0] && answered) {
      scenarios.relay.assertRecordedFirst(answered, completions[0].id);
      settledAt ??= Date.now();
      if (Date.now() - settledAt >= QUIET_MS && turnEnded(host.rollouts(), host.thread))
        return rows[0];
    }
    assert(
      Date.now() < end,
      `The message's hook ended by itself, and after ${FATE_MS} ms the message has ${rows.length} rows, ${completions.length} completions and ${answered ? "an" : "no"} answer`
    );
  }
}

/** Codex's own host process for scripts, under the engine of this session. */
function scriptHosts({ host, engine }: OpenedHost): Json[] {
  return owned((environment) => environment.includes(`CODEX_HOME=${host.codexHome}`))
    .filter(({ exe }) => basename(exe) === "codex-code-mode-host")
    .map((each) => ({ ...each, isChildOfTheEngine: each.parent === engine.pid }));
}

/** Waits for the hook of the second tool to end while the first stands still, and gives its input. */
async function secondHookEnded(
  { host, hookInputs }: OpenedHost,
  { tool, before }: SentDuringTool,
  { stdinPath, startedAt, input }: TakenHook,
  look: () => void
): Promise<Json> {
  const second = await reached(
    "the hook of a second tool to run and end while the first hook stands still",
    () => {
      look();
      for (const path of hookPidFiles(hookInputs)) {
        const captured = path.replace(/\.pids$/, ".stdin");
        if (before.has(path) || captured === stdinPath || !existsSync(captured)) continue;
        const raw = readFileSync(captured, "utf8");
        const pid = Number(readFileSync(path, "utf8").split(" ")[0]);
        if (
          raw.includes(`second-${tool}`) &&
          raw.trimEnd().endsWith("}") &&
          inspect(pid) === undefined
        )
          return { pid, input: JSON.parse(raw) as Json };
      }
      return undefined;
    },
    startedAt + GOES_ON_BY_MS - HOLD_AFTER_A_HOOK_MS - Date.now()
  );
  premise(
    second.input.session_id === host.thread &&
      second.input.hook_event_name === "PostToolUse" &&
      second.input.turn_id === input.turn_id &&
      second.input.tool_use_id !== input.tool_use_id,
    "The second hook is not that of another tool in the same turn"
  );
  return second;
}

/** The step after the script's first output that could make the plugin take the running hook for an ended one. */
async function misleadingStep(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool,
  taken: TakenHook,
  then: AfterFirstOutput,
  look: () => void
): Promise<{ boundary?: LocatedRow; facts: Json }> {
  const { host } = opened;
  const turnRow = (type: string): LocatedRow | undefined =>
    locatedRows(host).find(
      ({ row }) => row.payload?.type === type && row.payload.turn_id === taken.input.turn_id
    );
  if (then === "second-tool") {
    const second = await secondHookEnded(opened, sent, taken, look);
    await stillHeldFor(HOLD_AFTER_A_HOOK_MS, look);
    premise(
      !turnRow("task_complete") && !turnRow("turn_aborted"),
      "The turn ended while the first hook stood still, so no turn went on around it"
    );
    return { facts: { second } };
  }
  if (then === "held") {
    await reached(
      "the model to hold its answer to the script's first output",
      () => {
        look();
        return scenarios.model.requests.some(
          ({ latest, whole }) =>
            latest.includes(sent.tool) && whole.includes("Script running with cell ID")
        )
          ? true
          : undefined;
      },
      2_000
    );
    await asSetup(host.interrupt());
  }
  const type = then === "held" ? "turn_aborted" : "task_complete";
  const boundary = await reached(
    `the ${type} row of the hook's own turn`,
    () => {
      look();
      return turnRow(type);
    },
    3_000
  );
  await stillHeldFor(HOLD_MS, look);
  return { boundary, facts: { type, boundary } };
}

/**
 * A script gives its first output, and in two cases its turn ends, while the real hook of a tool in it still runs. The
 * hook has taken a person's message; it then ends by itself, and the message shows once, from that hook.
 */
export async function codexCodeMode(
  scenarios: CodexScenarios,
  name: string,
  dir: string
): Promise<void> {
  const then = CASES[name];
  if (then === undefined) throw new Refusal(`No code-mode case ${name}`);
  if (!isCodeMode()) throw new Refusal(`handled/${name} requires HOST_RECORDS_CODE_MODE=1`);
  if (escapeEndsScripts() !== (then !== "held"))
    throw new Refusal(
      `handled/${name} requires HOST_RECORDS_CODE_MODE_INTERRUPT ${then === "held" ? "to be 0" : "to be unset"}`
    );
  mkdirSync(dir, { recursive: true });
  const log = join(dir, "code-mode.jsonl");
  const note = (phase: string, facts: Json): void =>
    record(log, { at: Date.now(), phase, ...facts });
  const host = scenarios.host(dir, "no-daemon");
  const words = marker(name);
  const cell = randomUUID();
  const run: HookRun = { id: "" };
  let outcome = "the boundary was not reached";
  let failed = true;
  try {
    const opened = await openWithCapturedHooks(scenarios, host, log, { case: name, then });
    if (then === "held") scenarios.model.hold(afterFirstOutput(cell));
    const sent = await sendDuringTool(scenarios, opened, run, words, async () => {
      await host.type(cellPrompt(cell, TOOL_SECONDS, then));
      await reached(
        "the script of the prompt to start",
        () => locatedRows(host).some(({ row }) => isAskedRow(row, cell)) || undefined,
        30_000
      );
      return cell;
    });
    const taken = await stopAtTheTake(scenarios, opened, sent, run);
    const look = (): void => requireHeldAlone(scenarios, opened, sent, taken);

    const first = await reached(
      "the script's first output while the hook stands still",
      () => {
        look();
        return locatedRows(host).find(({ row }) => isAnsweredRow(row, cell));
      },
      5_000
    );
    premise(
      runningCell(first.row) !== undefined,
      `The script ended before its hook did: ${rowOutput(first.row).slice(0, 200)}`
    );
    premise(
      Date.parse(first.row.timestamp) >= taken.startedAt,
      "The script gave its first output before the hook began"
    );
    note("first-output-while-the-hook-runs", {
      first,
      cell: runningCell(first.row),
      hook: inspect(taken.hook.pid),
      hookAgeMs: Date.now() - taken.startedAt,
      scriptHosts: scriptHosts(opened),
    });

    const step = await misleadingStep(scenarios, opened, sent, taken, then, look);
    look();
    note("held-past-the-misleading-step", {
      ...step.facts,
      hook: inspect(taken.hook.pid),
      hookAgeMs: Date.now() - taken.startedAt,
    });
    await capture(scenarios, host, "held", words, sent.id, { taken, first, step });
    look();
    premise(
      Date.now() - taken.startedAt < GOES_ON_BY_MS,
      "The hook stood still for so long that Codex's own limit of 10 seconds could end it"
    );

    outcome = "the hook outlived the step; its own end and the message's fate are open";
    signal(taken.hook.pid, "SIGCONT");
    await reached(
      "the hook to end by itself before Codex's own limit",
      () => (sameProcess(taken.hook) ? undefined : true),
      taken.startedAt + ENDS_BY_MS - Date.now()
    );
    run.stopped = undefined;
    note("hook-ended-by-itself", { hookAgeMs: Date.now() - taken.startedAt });

    const row = await shownOnce(scenarios, opened, sent);
    const boundary = step.boundary ?? first;
    assert.equal(row.route, "hook", "The message shows from another way than its hook");
    assert.equal(
      row.row.payload.internal_chat_message_metadata_passthrough?.turn_id,
      taken.input.turn_id,
      "The message's row is not of the turn whose hook took it"
    );
    premise(
      row.rollout.path === boundary.path && row.start >= boundary.end,
      "Codex wrote the message's row before the step that the hook was to outlive"
    );
    note("shown-once", {
      row: { ...row, rollout: row.rollout.path },
      boundary,
      wait: locatedRows(host).find(
        ({ row: each }) =>
          each.payload?.type === "function_call_output" && each.payload.call_id === `wait_${cell}`
      ),
    });
    await capture(scenarios, host, "shown-once", words, sent.id, { taken });

    outcome = "shown once; whether a later turn brings a second copy is open";
    const later = await asSetup(scenarios.busyWithTool(host, 1));
    await host.idle();
    const after = await shownOnce(scenarios, opened, sent);
    assert.equal(after.start, row.start, "The message shows at another place after a later turn");
    const last = scenarios.model.requests.findLast(
      ({ thread, latest }) => thread === host.thread && latest.includes(later)
    );
    premise(last, "The later turn reached no model");
    const read = (JSON.parse(last.whole) as Json[]).filter(
      ({ type, role, content }) =>
        type === "message" &&
        (role === "user" || role === "developer") &&
        JSON.stringify(content).includes(words)
    );
    assert.equal(read.length, 1, "The agent's later request does not hold the message once");
    note("read-once", { later, request: last.number });
    outcome = "the message showed once, from the hook that outlived the step";
    failed = false;
  } catch (error) {
    note("failure", { outcome, error: String(error) });
    throw error;
  } finally {
    if (run.stopped && sameProcess(run.stopped)) signal(run.stopped.pid, "SIGCONT");
    scenarios.model.release(afterFirstOutput(cell));
    note("outcome", { failed, outcome });
    try {
      if (run.id !== "")
        await capture(scenarios, host, failed ? "failed" : "passed", words, run.id, { outcome });
      else if (host.active) await host.capture("failed-before-message");
    } catch (error) {
      note("capture-failure", { error: String(error) });
    }
  }
}
