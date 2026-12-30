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
  finishedNote,
  HOOK_ENDS_BY_MS,
  type HookRun,
  hookPidFiles,
  messageState,
  observeMessageWork,
  type OpenedHost,
  openWithCapturedHooks,
  requireAlive,
  requireGivenByTheHookAlone,
  type SentDuringTool,
  sameProcess,
  sendDuringTool,
  stopAtTheTake,
  type TakenHook,
} from "./host-records-codex-dropped-hook";
import { type CodexHost, marker } from "./host-records-codex-host";
import { inspect, owned, signal } from "./host-records-codex-process";
import { type ShownRow, turnEnded } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { DeadlineError, type Json, Refusal, record } from "./host-records-runtime";

/** The message comes while a tool of this length runs. Its hook starts about a second before the script's first output. */
const TOOL_SECONDS = 9;
/**
 * Hook ages, in milliseconds: the step after the first output must come by the first, the hook stands still until the
 * second, and it must go on by the third. D looks at a taken message every 250 ms, so it looks many times in between.
 */
const STEP_BY_MS = 4_000;
const HELD_UNTIL_MS = 7_000;
const GOES_ON_BY_MS = 8_000;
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

const turnRow = (host: CodexHost, type: string, turnId: string): LocatedRow | undefined =>
  locatedRows(host).find(({ row }) => row.payload?.type === type && row.payload.turn_id === turnId);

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
  const { rows, completions } = messageState(scenarios, opened, sent);
  assert.equal(rows.length, 0,
    "The message was given while the process of the hook that took it still ran");
  requireGivenByTheHookAlone(opened, sent);
  assert.equal(completions.length, 0, "The message was recorded as handled while no row showed it");
  scenarios.relay.assertHeld(sent.delivery);
}

function requireHeldAfterStep(
  scenarios: CodexScenarios,
  opened: OpenedHost,
  sent: SentDuringTool,
  taken: TakenHook
): void {
  try {
    requireHeldAlone(scenarios, opened, sent, taken);
  } catch (error) {
    if (error instanceof assert.AssertionError) {
      const previous = error.message;
      const stack = error.stack;
      error.message = `After the misleading step: ${previous}`;
      error.stack = stack?.replace(previous, error.message);
    }
    throw error;
  }
}

/** Looks again and again until the time `end`, and once after it. */
async function stillHeldUntil(end: number, look: () => void): Promise<void> {
  for (; Date.now() < end; await Bun.sleep(50)) look();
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
    const { rows, completions, answered } = messageState(scenarios, opened, sent);
    requireGivenByTheHookAlone(opened, sent);
    if (rows[0] && completions[0] && answered) {
      scenarios.relay.assertRecordedFirst(answered, completions[0].id);
      settledAt ??= Date.now();
      if (Date.now() - settledAt >= QUIET_MS && turnEnded(host.rollouts(), host.thread))
        return rows[0];
    } else settledAt = undefined;
    if (Date.now() >= end)
      throw new DeadlineError(
        "the message to show once after its hook ended by itself",
        FATE_MS,
        `${rows.length} rows, ${completions.length} completions and ${answered ? "an" : "no"} answer`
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
      look();
      return undefined;
    },
    startedAt + STEP_BY_MS - Date.now()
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
  if (then === "second-tool")
    return { facts: { second: await secondHookEnded(opened, sent, taken, look) } };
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
      const found = turnRow(host, type, taken.input.turn_id);
      if (found) return found;
      look();
      return undefined;
    },
    taken.startedAt + STEP_BY_MS - Date.now()
  );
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
    premise(!locatedRows(host).some(({ row }) =>
      row.type === "response_item" && String(row.payload?.type).endsWith("_output")),
      "The fresh code-mode fixture already has a tool output before its first tool");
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
        const found = locatedRows(host).find(({ row }) => isAnsweredRow(row, cell));
        if (found) return found;
        look();
        return undefined;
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
    const steppedAt = Date.now();
    premise(
      steppedAt - taken.startedAt <= STEP_BY_MS,
      "The step came too late for the hook to stand still long enough after it"
    );
    note("misleading-step-reached", {
      ...step.facts, steppedAt, hook: inspect(taken.hook.pid),
      hookAgeMs: steppedAt - taken.startedAt, finished: finishedNote(sent, taken.note) ?? null,
    });
    const afterStep = (): void => requireHeldAfterStep(scenarios, opened, sent, taken);
    afterStep();
    await Promise.all([
      asSetup(capture(scenarios, host, "held", words, sent.id, { taken, first, step })),
      stillHeldUntil(taken.startedAt + HELD_UNTIL_MS, afterStep),
    ]);
    afterStep();
    premise(
      then !== "second-tool" ||
        !["task_complete", "turn_aborted"].some((type) => turnRow(host, type, taken.input.turn_id)),
      "The turn ended while the first hook stood still, so no turn went on around it"
    );
    premise(
      Date.now() - taken.startedAt < GOES_ON_BY_MS,
      "The hook stood still for so long that Codex's own limit of 10 seconds could end it"
    );
    note("held-past-the-misleading-step", {
      ...step.facts,
      hook: inspect(taken.hook.pid),
      hookAgeMs: Date.now() - taken.startedAt,
      heldAfterTheStepMs: Date.now() - steppedAt,
    });

    outcome = "the hook outlived the step; its own end and the message's fate are open";
    signal(taken.hook.pid, "SIGCONT");
    await observeMessageWork(scenarios, opened, sent, reached(
      "the hook to end by itself before Codex's own limit",
      () => (sameProcess(taken.hook) ? undefined : true),
      taken.startedAt + HOOK_ENDS_BY_MS - Date.now()
    ));
    run.stopped = undefined;
    const finished = finishedNote(sent, taken.note);
    note("hook-ended-by-itself", {
      hookAgeMs: Date.now() - taken.startedAt,
      finished: finished ?? null,
    });

    const row = await shownOnce(scenarios, opened, sent);
    assert.equal(
      typeof (finished ?? finishedNote(sent, taken.note))?.at,
      "number",
      'The hook gave its message and left no "finished" note'
    );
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
    await asSetup(capture(scenarios, host, "shown-once", words, sent.id, { taken }));

    outcome = "shown once; whether a later turn brings a second copy is open";
    const later = await observeMessageWork(scenarios, opened, sent, asSetup(scenarios.busyWithTool(host, 1)));
    await observeMessageWork(scenarios, opened, sent, asSetup(host.idle()));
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
