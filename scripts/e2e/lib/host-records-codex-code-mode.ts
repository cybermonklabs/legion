import type { CodexHost } from "./host-records-codex-host";
import type { RolloutRow } from "./host-records-codex-rollout";
import { DeadlineError, type Json, Refusal, until } from "./host-records-runtime";

const MODE = "HOST_RECORDS_CODE_MODE";
const INTERRUPT = "HOST_RECORDS_CODE_MODE_INTERRUPT";

function flag(name: string): boolean | undefined {
  const value = process.env[name];
  if (value === undefined || value === "") return undefined;
  if (value !== "0" && value !== "1") throw new Refusal(`${name} must be 0 or 1, and is ${value}`);
  return value === "1";
}

/** Whether the run's Codex calls its tools from scripts, as its own listed models do, or directly. */
export function isCodeMode(): boolean {
  return flag(MODE) === true;
}

/** Whether Escape ends a running script with the tools in it, which Codex 0.171.0 does by default. */
export function escapeEndsScripts(): boolean {
  const asked = flag(INTERRUPT);
  if (asked !== undefined && !isCodeMode()) throw new Refusal(`${INTERRUPT} needs ${MODE}=1`);
  return asked !== false;
}

/** The lines that a host's config.toml ends with; none for a run in direct mode. */
export function codeModeConfig(): string[] {
  const endsScripts = escapeEndsScripts();
  if (!isCodeMode()) return [];
  return [
    "[features]",
    "code_mode_only = true",
    ...(endsScripts ? [] : ["code_mode_interrupt = false"]),
  ];
}

export function premise(holds: unknown, otherwise: string): asserts holds {
  if (!holds) throw new Refusal(otherwise);
}

const refusal = (error: unknown): Refusal =>
  error instanceof Refusal
    ? error
    : new Refusal(
        `The run did not reach its boundary: ${error instanceof Error ? error.message : error}`,
        { cause: error }
      );

/** A step of the run itself, which asks nothing about the product: where it fails in any way, the run is refused. */
export async function asSetup<T>(work: Promise<T>): Promise<T> {
  try {
    return await work;
  } catch (error) {
    throw refusal(error);
  }
}

/** Waits for a step of the run and refuses where it comes too late. What `read` itself throws stays as it is. */
export async function reached<T>(
  what: string,
  read: () => T | undefined | Promise<T | undefined>,
  ms: number
): Promise<T> {
  try {
    return await until(what, read, Math.max(1, ms));
  } catch (error) {
    throw error instanceof DeadlineError ? refusal(error) : error;
  }
}

const NOT_OFFERED = "HOST-RECORDS-TOOL-NOT-OFFERED";
const TOOL_ERROR = "HOST-RECORDS-TOOL-ERROR";
const RUNNING = /^Script running with cell ID (\S+)/;
/** Longer than any tool of a schedule, so that a script gives its output once, at its end. */
const WHOLE_SCRIPT_MS = 600_000;
/**
 * The time that Codex's description of `exec` gives as its example. Codex 0.171.0 itself waits 30 seconds
 * (`DEFAULT_CODE_MODE_EXEC_YIELD_TIME_MS`), and a hook that stands still that long meets its own limit of 10 first.
 */
const FIRST_OUTPUT_MS = 10_000;
/** `exec_command` gives a command that runs longer than this back unfinished; its default is 10 seconds. */
const WHOLE_COMMAND_MS = 30_000;

export type AfterFirstOutput = "second-tool" | "end-turn" | "held";
const CELL = /HOST-RECORDS-CELL:([0-9a-f-]{36}):(\d+):(second-tool|end-turn|held)/;

/** Asks for a script that gives its first output after `FIRST_OUTPUT_MS`, and says what the model does then. */
export const cellPrompt = (id: string, seconds: number, then: AfterFirstOutput): string =>
  `HOST-RECORDS-CELL:${id}:${seconds}:${then}`;
/** What `CodexModel.hold` takes to keep back the model's answer to the first output of the script `id`. */
export const afterFirstOutput = (id: string): string => `after-first-output:${id}`;

/** Each once, since the stand-in model sees the same answer in every later request of a turn. */
const faults = new Set<string>();

/**
 * Refuses a schedule that passed, or that waited in vain, although a stand-in script did not do what the model asked.
 * Any other failure is a finding about the product: it stays what it is, and gets the fault as a note.
 */
export function requireNoScriptFault(found?: unknown): void {
  const seen = [...faults];
  faults.clear();
  if (seen.length === 0) return;
  const note = `The stand-in model's script did not run as written: ${seen.join("; ")}`;
  if (found === undefined) throw new Refusal(note);
  if (found instanceof DeadlineError || found instanceof Refusal)
    throw new Refusal(`${note}. The schedule had ended with: ${found}`, { cause: found });
  if (found instanceof Error) {
    found.stack = `${found.stack ?? found}\n${note}`;
    found.message = `${found.message}\n${note}`;
  }
}

/** Whether a script did not do what it was written for. An error of an Envoy tool can be the product's, so it is none. */
function isFaulty(tool: string, answer: string): boolean {
  return (
    answer.startsWith("Script failed") ||
    answer.includes(NOT_OFFERED) ||
    (tool === "exec_command" && answer.includes(TOOL_ERROR))
  );
}

export function offeredTools(tools: unknown): string[] {
  if (!Array.isArray(tools)) return [];
  return tools.map((tool: Json) =>
    tool.name === undefined ? String(tool.type) : `${tool.type}:${tool.name}`
  );
}

function script({ tool, args }: { tool: string; args: Json }, yieldMs: number): string {
  return [
    `// @exec: ${JSON.stringify({ yield_time_ms: yieldMs })}`,
    "const named = ALL_TOOLS.map(({ name }) => name)",
    `  .filter((name) => name === ${JSON.stringify(tool)} || name.endsWith(${JSON.stringify(`__${tool}`)}));`,
    `if (named.length !== 1) text(${JSON.stringify(`${NOT_OFFERED} ${tool} `)} + JSON.stringify(named));`,
    "else {",
    "  try {",
    `    text(await tools[named[0]](${JSON.stringify(args)}));`,
    "  } catch (error) {",
    `    text(${JSON.stringify(`${TOOL_ERROR} `)} + error);`,
    "  }",
    "}",
  ].join("\n");
}

function outputText(output: unknown): string {
  if (typeof output === "string") return output;
  if (!Array.isArray(output)) return "";
  return output.map((part: Json) => part?.text ?? "").join("\n");
}

function answerTo(items: readonly Json[], callId: string): string | undefined {
  const found = items.find(
    ({ type, call_id }) => call_id === callId && String(type).endsWith("_output")
  );
  return found === undefined ? undefined : outputText(found.output);
}

const sinceTheUser = (input: readonly Json[]): Json[] =>
  input.slice(input.findLastIndex((item) => item.role === "user") + 1);

/** The held answer that a request asks for, where it carries the first output of a script that says so. */
export function heldAnswer(latest: string, input: readonly Json[]): string | undefined {
  const [, id, , then] = CELL.exec(latest) ?? [];
  return then === "held" && answerTo(sinceTheUser(input), `call_${id}`) !== undefined
    ? afterFirstOutput(id!)
    : undefined;
}

/** What a model in code mode does next: a script, a wait for one, or nothing more (`undefined`). */
export function codeModeItem(
  request: { offered: readonly string[]; latest: string; input: readonly Json[]; number: number },
  step: { tool: string; key: string; args: Json } | undefined
): Json | undefined {
  const { offered, latest, number } = request;
  const cell = CELL.exec(latest);
  if (cell === null && step === undefined) return undefined;
  if (!offered.includes("custom:exec")) {
    faults.add(`Codex offered no exec tool, only ${offered.join(", ") || "nothing"}`);
    return undefined;
  }
  const since = sinceTheUser(request.input);
  const asked = (callId: string): boolean => since.some(({ call_id }) => call_id === callId);
  const exec = (callId: string, input: string): Json => ({
    type: "custom_tool_call",
    call_id: callId,
    name: "exec",
    input,
  });
  if (cell === null) {
    const { key, ...call } = step!;
    if (!asked(`call_${key}`)) return exec(`call_${key}`, script(call, WHOLE_SCRIPT_MS));
    const answer = answerTo(since, `call_${key}`) ?? "no output";
    if (!answer.startsWith("Script completed") || isFaulty(call.tool, answer))
      faults.add(`${call.tool} answered ${answer.slice(0, 300)}`);
    return undefined;
  }
  const [, id, seconds, then] = cell;
  for (const call of [`call_${id}`, `second_${id}`, `wait_${id}`]) {
    const answer = answerTo(since, call);
    if (answer !== undefined && isFaulty("exec_command", answer))
      faults.add(`${call} answered ${answer.slice(0, 300)}`);
  }
  const command = (cmd: string): string =>
    script(
      { tool: "exec_command", args: { cmd, yield_time_ms: WHOLE_COMMAND_MS } },
      FIRST_OUTPUT_MS
    );
  if (!asked(`call_${id}`))
    return exec(`call_${id}`, command(`sleep ${seconds}; echo finished-${id}`));
  const running = RUNNING.exec(answerTo(since, `call_${id}`) ?? "")?.[1];
  if (then !== "second-tool" || running === undefined) return undefined;
  if (!asked(`second_${id}`)) return exec(`second_${id}`, command(`echo second-${id}`));
  if (asked(`wait_${id}`)) return undefined;
  return {
    type: "function_call",
    id: `fc_${number}`,
    call_id: `wait_${id}`,
    name: "wait",
    arguments: JSON.stringify({ cell_id: running, yield_time_ms: WHOLE_SCRIPT_MS }),
  };
}

/** Whether a row asks for the tool of `id`: the call itself, or in code mode the script around it. */
export function isAskedRow({ payload }: Json, id: string): boolean {
  if (payload?.call_id !== `call_${id}`) return false;
  return isCodeMode()
    ? payload.type === "custom_tool_call" && payload.name === "exec"
    : payload.type === "function_call";
}

/** Whether a row holds what the model got for `isAskedRow`; in code mode it can come while the tool still runs. */
export function isAnsweredRow({ payload }: Json, id: string): boolean {
  return (
    payload?.call_id === `call_${id}` &&
    payload.type === (isCodeMode() ? "custom_tool_call_output" : "function_call_output")
  );
}

export const rowOutput = ({ payload }: Json): string => outputText(payload?.output);
export const runningCell = (row: Json): string | undefined => RUNNING.exec(rowOutput(row))?.[1];

export type LocatedRow = RolloutRow & { path: string };
export function locatedRows(host: CodexHost): LocatedRow[] {
  return host.rollouts().flatMap(({ path, rows }) => rows.map((each) => ({ path, ...each })));
}

/** Refuses a host whose Codex offers the model other tools than the run's mode has, and gives what it offers. */
export function requireToolMode(host: CodexHost): string[] {
  const offered =
    host.model.requests.findLast(({ thread }) => thread === host.thread)?.offered ?? [];
  const isScripted = offered.includes("custom:exec") && offered.includes("function:wait");
  const isDirect = offered.includes("function:exec_command");
  premise(
    isCodeMode() ? isScripted && !isDirect : isDirect && !offered.includes("custom:exec"),
    `Codex does not run in ${isCodeMode() ? "code" : "direct"} mode; it offers ${offered.join(", ") || "nothing"}`
  );
  return offered;
}

const INNER_ID = /^exec-[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

/**
 * Refuses a captured hook input that is not of the tool of `id`, and gives the rows that show it. A tool in a script
 * has an id of its own, which no call row holds; Codex names it only in the row of the finished command.
 */
export async function requireToolOf(host: CodexHost, id: string, input: Json): Promise<Json> {
  const rows = locatedRows(host).map(({ row }) => row);
  premise(
    rows.some((row) => isAskedRow(row, id)),
    `No row asks for the tool ${id}`
  );
  const toolUseId = String(input.tool_use_id);
  const calls = rows.filter(
    ({ type, payload }) => type === "response_item" && payload?.call_id === toolUseId
  );
  if (isCodeMode())
    premise(
      INNER_ID.test(toolUseId) && calls.length === 0,
      `The hook's tool_use_id ${toolUseId} is not that of a tool in a script`
    );
  else premise(toolUseId === `call_${id}`, `The hook's tool_use_id ${toolUseId} is not call_${id}`);
  const command = await reached(
    `the row of the finished command ${toolUseId}`,
    () =>
      locatedRows(host)
        .map(({ row }) => row)
        .find(
          ({ payload }) =>
            payload?.type === "item_completed" &&
            payload.item?.type === "CommandExecution" &&
            payload.item.id === toolUseId
        ),
    1_500
  );
  premise(
    command.payload.turn_id === input.turn_id &&
      JSON.stringify(command.payload.item.command).includes(`-${id}`),
    `The finished command ${toolUseId} is not that of the tool ${id} in the hook's turn`
  );
  return { toolUseId, callRows: calls.length, command };
}
