import { type FileHandle, open, readFile, rm } from "node:fs/promises";
import { join } from "node:path";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { decode } from "@toon-format/toon";
import {
  comparableLines,
  PICTURE_PLACEHOLDER,
} from "../../../packages/contracts/src/dispatch-text-rules";
import { legacyDispatchIssueSubject } from "../../../packages/contracts/src/subject";
import { CONTROLLER_START_TAG } from "../../../packages/pi-shared/src/startup-turn";
import type { ComposerPicture, ConversationPage, StoredSend } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  DISPATCH_ANSWER,
  DISPATCH_ANSWERS_SOURCE,
  earlierTurnsCases,
  failureStatus,
  type HeldTurnWitness,
  type JudgedPhase,
  type Report,
} from "./live-conversation-check";
import { startNativeTerminal, startStandInModel } from "./live-conversation-native-terminal";
import {
  blocks,
  claudeInput,
  digest,
  type Fields,
  fields,
  fixturePng,
  isPiModeKind,
  Journal,
  legacySession,
  piCollabSender,
  piCustomKinds,
  piCustomWords,
  piInstructionMarker,
  piIrcSender,
  piModeEntry,
  piModeLog,
  piModePrompts,
  piRawMarker,
  type Rig,
  RpcRefused,
  type Runtime,
  render,
  rpc as sendRpc,
  type TranscriptRow,
  text,
  transcript,
  waitFor,
  idle as waitIdle,
} from "./live-conversation-runtime";

export const user = "agent-message-user";
export const assistant = "agent-message-assistant";
const piSource = (row: TranscriptRow) => `e:omp:${text(row.id)}`;
export const claudeSource = (row: TranscriptRow) => `e:${text(row.uuid)}`;
export const piPersonId = (row: TranscriptRow) => {
  const { timestamp, tag } = fields(row.message);
  return typeof timestamp === "number"
    ? `u${timestamp}${typeof tag === "string" ? `:${tag}` : ""}`
    : "";
};
/** The id Oh My Pi's stream draws its assistant message on `row` under, `main`'s as the head's
 *  (`keyFor` in packages/pi-shared/src/agent-stream.ts): `a<timestamp>`; "" for another row. A
 *  reply case names its row by it, so another reply of the same words is never taken for it. */
export const piAssistantId = (row: TranscriptRow) => {
  const { role, timestamp } = fields(row.message);
  return row.type === "message" && role === "assistant" && typeof timestamp === "number"
    ? `a${timestamp}`
    : "";
};
// Main's publisher keys a person's row of Claude Code by the row's own uuid.
const oldClaudePersonId = (row: TranscriptRow) =>
  typeof row.uuid === "string" ? `u:${row.uuid}` : "";
export const envoySource = "Envoy message from conversation-driver";
// The label of a pane row no record names, written out so the check does not read it from the
// plugin it judges.
const paneSenderNotRecorded =
  "sender not recorded: Claude Code, Legion, a person, another session, Dispatch, a notice or a program the session runs";
const piCustomSources: Record<(typeof piCustomKinds)[number], string> = {
  "irc:incoming": piIrcSender,
  "mid-run-todo-nudge": "Oh My Pi mid-run todo nudge",
  "eval-state-context": "Oh My Pi eval state context",
  "launch-completion": "Oh My Pi launch completion",
  "lsp-late-diagnostic": "Oh My Pi LSP diagnostic",
  "session-stop-continuation": "Oh My Pi session-stop continuation",
  "tool-call-loop-redirect": "Oh My Pi tool-call loop redirect",
  "skill-notice": "Oh My Pi skill notice",
  "session-persistence-error": "Oh My Pi session persistence error",
  "skill-prompt": "Oh My Pi skill prompt",
  "legion-phase-reminder": "Legion phase reminder",
  advisor: "Oh My Pi advisor",
  "autoresearch-resume": "Oh My Pi autoresearch",
  "chillax-notice": "Oh My Pi chillax keyword",
  "gemini-tool-call-reminder": "Oh My Pi Gemini stream guard",
  "goal-continuation": "Oh My Pi goal mode",
  "goal-mode-context": "Oh My Pi goal mode",
  "image-attachment": "Oh My Pi image attachment notice",
  "legion-cyber-policy-retry": "Legion cyber policy retry",
  "legion-stall-restart": "Legion stall restart",
  "live-delegation": "Oh My Pi live voice delegation",
  "memory-recall": "Oh My Pi memory",
  "memory-recall-changes": "Oh My Pi memory",
  "model-fallback-notice": "Oh My Pi turn recovery",
  "orchestrate-notice": "Oh My Pi orchestrate keyword",
  "resolve-reminder": "Oh My Pi preview resolution",
  "session-transfer": "Oh My Pi session transfer",
  "settings-notice": "Oh My Pi settings notice",
  "thinking-loop-redirect": "Oh My Pi thinking-loop redirect",
  "todo-error-reminder": "Oh My Pi todo error reminder",
  "ttsr-injection": "Oh My Pi time-traveling stream rules",
  "workflow-notice": "Oh My Pi workflowz keyword",
  "xdev-mount-notice": "Oh My Pi xdev mount notice",
  "inbox-message": "Oh My Pi plug-in or hook context",
  "post-compaction-reminder": "Oh My Pi plug-in or hook context",
  "post-compaction-stream-goals": "Oh My Pi plug-in or hook context",
  "post-compaction-subagent-reminder": "Oh My Pi plug-in or hook context",
  "rules-refresh": "Oh My Pi plug-in or hook context",
  "served-model-notice": "Oh My Pi plug-in or hook context",
  "native-legacy-probe": "Oh My Pi plug-in or hook context",
  "anthropic-usage-wrap-up": "Oh My Pi runtime",
  "autolearn-nudge": "Oh My Pi runtime",
  "background-tan-dispatch": "Oh My Pi runtime",
  "checkpoint-active-reminder": "Oh My Pi runtime",
  "collab-entry-too-large": "Oh My Pi runtime",
  "collab-prompt": piCollabSender,
  "eager-task-prelude": "Oh My Pi runtime",
  "eager-todo-prelude": "Oh My Pi runtime",
  "eval-prelude-notice": "Oh My Pi runtime",
  "experimental-context-notes-reminder": "Oh My Pi runtime",
  "goal-budget-limit": "Oh My Pi runtime",
  "image-attachment-description": "Oh My Pi runtime",
  "interrupted-thinking": "Oh My Pi runtime",
  "legion-watched-workflows": "Legion watched workflows",
  "per-call-model-notice": "Oh My Pi runtime",
  "plan-mode-context": "Oh My Pi runtime",
  "plan-mode-reference": "Oh My Pi runtime",
  "plan-yolo-handoff": "Oh My Pi runtime",
  "prewalk-checklist": "Oh My Pi runtime",
  "prewalk-continue": "Oh My Pi runtime",
  "session-agent-notice": "Oh My Pi runtime",
  "skillful-notice": "Oh My Pi runtime",
  "streaming-edit-recovery": "Oh My Pi runtime",
  "task-agent-notice": "Oh My Pi runtime",
  "unavailable-custom-tools": "Oh My Pi runtime",
  "video-attachment": "Oh My Pi runtime",
};
export const includes = (row: TranscriptRow, marker: string) =>
  render(row.message ?? row.content).includes(marker);
export const roleOf = (row: TranscriptRow) => fields(row.message).role;
export const custom = (type: string) => (row: TranscriptRow) => row.customType === type;
const typeIs = (type: string) => (row: TranscriptRow) => row.type === type;
const roleIs = (role: string) => (row: TranscriptRow) => roleOf(row) === role;
const attachment = (type: string) => (row: TranscriptRow) =>
  row.type === "attachment" && fields(row.attachment).type === type;

export const nonempty = (value: unknown): string[] =>
  typeof value === "string" && value !== "" ? [value] : [];

function contentParts(value: unknown): string[] {
  if (typeof value === "string") return nonempty(value);
  return blocks(value).flatMap((part) =>
    part.type === "image" ? [PICTURE_PLACEHOLDER] : part.type === "text" ? nonempty(part.text) : []
  );
}

export const messageBody = (row: TranscriptRow) => contentParts(fields(row.message).content);
export const customBody = (row: TranscriptRow) =>
  contentParts(row.content ?? fields(row.message).content);
const piSummary = (row: TranscriptRow) => nonempty(row.summary);

function executionBody(row: TranscriptRow): string[] {
  const message = fields(row.message);
  return [
    ...nonempty(message.role === "bashExecution" ? message.command : message.code),
    ...nonempty(message.output),
    ...blocks(message.images)
      .filter((image) => image.type === "image")
      .map(() => PICTURE_PLACEHOLDER),
  ];
}

function fileBody(row: TranscriptRow): string[] {
  return blocks(fields(row.message).files).flatMap((file) => [
    ...(text(file.path) ? [`@${text(file.path)}`] : []),
    ...nonempty(file.content),
    ...(fields(file.image).type === "image" ? [PICTURE_PLACEHOLDER] : []),
  ]);
}

const claudeMessageBody = (row: TranscriptRow) => nonempty(messageBody(row).join("\n"));
const envoyBody = (value: unknown) => nonempty(/^ {2}summary: (.+)$/m.exec(text(value))?.[1]);
export const claudeEnvoyBody = (row: TranscriptRow) => envoyBody(messageBody(row).join("\n"));

/** What a slash command printed without the tag Claude Code wraps it in, or `undefined` where the
 *  row is no command's output. The row is `system` (`local_command`) or `user`, by command. */
function commandOutputBody(row: TranscriptRow): string[] | undefined {
  const output = /^<(local-command-(?:stdout|stderr))>([\s\S]*)<\/\1>$/.exec(
    customBody(row).join("\n")
  );
  return output ? nonempty(output[2]?.trim()) : undefined;
}

export type Selector = (row: TranscriptRow) => boolean;
export function event(
  kind: string,
  operation: string,
  source: string,
  test: Selector,
  eventBody: Check["eventBody"],
  id: Check["id"] = piSource
): Check {
  return {
    baseline: "missing",
    eventBody,
    id,
    kind,
    operation,
    select: (rows) => rows.find(test),
    source,
    testId: user,
  };
}

function claudeAttachment(kind: string, operation: string, source: string, type: string): Check {
  return {
    ...event(kind, operation, `Claude Code ${source}`, attachment(type), undefined, claudeSource),
    attachment: { kind: type },
  };
}

/** The task reminder case's row (`taskReminder`), and where it took it from. */
export type TaskReminderTaken = {
  row: TranscriptRow;
  taken: "the queued turn's" | "the phase's first";
  queuedTurn: { bashResult?: number; queuedInput?: number };
};

/**
 * A `task_reminder` attachment of the phase's rows `rows`: the first written after line `after` and
 * before line `before` (the queued turn's Bash result and its queued input) where there is one,
 * and else the phase's first, since Claude Code writes a task reminder at a cadence of its own.
 */
export function taskReminder(
  rows: readonly TranscriptRow[],
  after: number | undefined,
  before: number | undefined
): TaskReminderTaken | undefined {
  const reminders = rows.filter(attachment("task_reminder"));
  const queuedTurn = { bashResult: after, queuedInput: before };
  const inside = reminders.find(
    (row) => after !== undefined && before !== undefined && row.line > after && row.line < before
  );
  if (inside !== undefined) return { row: inside, taken: "the queued turn's", queuedTurn };
  const first = reminders[0];
  return first === undefined ? undefined : { row: first, taken: "the phase's first", queuedTurn };
}

/** The row of what the slash command `command` printed, which Claude Code writes after its echo. */
function commandOutput(operation: string, command: string): Check {
  return {
    baseline: "missing",
    eventBody: commandOutputBody,
    id: claudeSource,
    kind: `slash command output (${command})`,
    operation,
    select: (rows) => {
      const echo = rows.find(
        (row) => row.type === "user" && includes(row, `<command-name>${command}</command-name>`)
      );
      const parent = text(echo?.uuid);
      return parent === ""
        ? undefined
        : rows.find((row) => row.parentUuid === parent && commandOutputBody(row) !== undefined);
    },
    source: "Claude Code command output",
    testId: user,
  };
}

export function words(
  kind: string,
  operation: string,
  role: "assistant" | "user",
  marker: string,
  select: Selector = textFrom(role, marker)
): Check {
  return {
    baseline: "shown",
    kind,
    marker,
    operation,
    role,
    select: (rows) => rows.find(select),
    testId: role === "assistant" ? assistant : user,
  };
}

export function exactUserText(row: TranscriptRow, input: string): boolean {
  if ((row.type !== "message" && row.type !== "user") || roleOf(row) !== "user") return false;
  const content = fields(row.message).content;
  if (typeof content === "string") return content === input;
  const parts = blocks(content);
  return parts.length === 1 && parts[0]?.type === "text" && parts[0].text === input;
}

function promptEvent(
  kind: string,
  operation: string,
  source: string,
  input: string,
  runtime: "pi" | "cc",
  admitted: Selector
): Check {
  return {
    ...event(
      kind,
      operation,
      source,
      (row) => exactUserText(row, input) && admitted(row),
      messageBody,
      runtime === "pi" ? piSource : claudeSource
    ),
    baseline: "wrong source",
    baselinePersonId: runtime === "pi" ? piPersonId : oldClaudePersonId,
    marker: input,
    role: "user",
  };
}

export function bashCall(row: TranscriptRow, runtime: "pi" | "cc", command: string): string {
  if (roleOf(row) !== "assistant" || row.type !== (runtime === "pi" ? "message" : "assistant"))
    return "";
  const part = blocks(fields(row.message).content).find(
    (part) =>
      part.type === (runtime === "pi" ? "toolCall" : "tool_use") &&
      part.name === (runtime === "pi" ? "bash" : "Bash") &&
      fields(runtime === "pi" ? part.arguments : part.input).command === command
  );
  return text(part?.id);
}

/**
 * The title the session's own record of call `id` on `row` gives it, as each plugin of this
 * checkout titles a shell call: Claude Code's own description of the call, else its command's
 * first line; Oh My Pi's intent of it, else the tool's name.
 */
export function bashTitle(row: TranscriptRow, runtime: "pi" | "cc", id: string): string {
  const part = blocks(fields(row.message).content).find((part) => part.id === id);
  const firstLine = (value: unknown) =>
    text(value)
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "");
  if (runtime === "pi") return text(part?.intent) || "bash";
  const input = fields(part?.input);
  return firstLine(input.description) ?? firstLine(input.command) ?? "Bash";
}

export function bashResult(row: TranscriptRow, runtime: "pi" | "cc", id: string): boolean {
  const message = fields(row.message);
  return runtime === "pi"
    ? message.role === "toolResult" && message.toolCallId === id
    : row.type === "user" &&
        blocks(message.content).some(
          (part) => part.type === "tool_result" && part.tool_use_id === id
        );
}

/** The cases of the session's shell call of exactly `command`, which `operation` asks for, and of
 *  its result: each drawn on the call's card, titled as the session's record titles it
 *  (`bashTitle`), the result with its words. */
export function tools(operation: string, runtime: "pi" | "cc", command: string): Check[] {
  const name = runtime === "pi" ? "bash" : "Bash";
  const selectCall = (rows: TranscriptRow[]) => rows.find((row) => bashCall(row, runtime, command));
  return (["call", "result"] as const).map((kind) => ({
    baseline: "shown",
    kind: `tool ${kind}`,
    operation,
    select: (rows) => {
      const call = selectCall(rows);
      if (!call || kind === "call") return call;
      const id = bashCall(call, runtime, command);
      return rows.find((row) => row.line > call.line && bashResult(row, runtime, id));
    },
    testId: assistant,
    tool: (row, rows) => {
      const call = kind === "call" ? row : selectCall(rows);
      if (!call) return undefined;
      const id = bashCall(call, runtime, command);
      if (!id) return undefined;
      const title = bashTitle(call, runtime, id);
      if (kind === "call") return { command, id, kind, name, title, toolKind: "execute" };
      const message = fields(row.message);
      const content =
        runtime === "pi"
          ? message.content
          : blocks(message.content).find(
              (part) => part.type === "tool_result" && part.tool_use_id === id
            )?.content;
      const output =
        typeof content === "string"
          ? content
          : blocks(content)
              .map((part) => text(part.text))
              .join("\n");
      return { command, id, kind, name, output, title, toolKind: "execute" };
    },
  }));
}

export function only(runtime: "pi" | "cc", rows: TranscriptRow[], id: string): TranscriptRow[] {
  return runtime === "pi"
    ? rows
    : rows.filter(
        (row) => row.sessionId === id && row.isSidechain !== true && row.agentId === undefined
      );
}

export function textFrom(role: "assistant" | "user", marker: string): Selector {
  return (row) =>
    (row.type === "message" || row.type === role) &&
    roleOf(row) === role &&
    blocks(fields(row.message).content).some(
      (part) => part.type === "text" && text(part.text).includes(marker)
    );
}

export function answerTo(
  rows: TranscriptRow[],
  input: string,
  marker: string
): TranscriptRow | undefined {
  const start = rows.findIndex(textFrom("user", input));
  if (start === -1) return undefined;
  const answer = textFrom("assistant", marker);
  const nextInput = textFrom("user", "");
  for (let index = start + 1; index < rows.length; index++) {
    const row = rows[index];
    if (!row) break;
    if (answer(row)) return row;
    if (row.isMeta !== true && nextInput(row)) break;
  }
  return undefined;
}

export function exactPiReply(row: TranscriptRow, reply: string): boolean {
  if (row.type !== "message" || roleOf(row) !== "assistant") return false;
  const parts = blocks(fields(row.message).content).filter((part) => part.type !== "thinking");
  return parts.length === 1 && parts[0]?.type === "text" && parts[0].text === reply;
}

/** Whether `row` is an Oh My Pi reply whose record says it ended on an error, naming the error. */
export function endedOnError(row: TranscriptRow): boolean {
  const message = fields(row.message);
  return (
    row.type === "message" &&
    message.role === "assistant" &&
    message.stopReason === "error" &&
    nonempty(message.errorMessage).length > 0
  );
}

/**
 * The notice the head's Oh My Pi plugin sends of the phase's reply that ended on an error
 * (`failedReplyEvent` in packages/pi-shared/src/agent-stream-frames.ts), a row of a kind `main`'s
 * web knows (c-old-clients step 2): an event under `Oh My Pi`, its id `e:omp:failed:` and the
 * reply's own, drawn right after the reply's row, its body its frame's own words, which say the
 * error as the reply's record names it: in the words Oh My Pi keeps to show it where it keeps
 * them, else in its message.
 */
export function failedReplyNotice(operation: string): Check {
  return {
    ...event(
      "failed-reply notice",
      operation,
      "Oh My Pi",
      endedOnError,
      undefined,
      (row) => `e:omp:failed:${piAssistantId(row)}`
    ),
    replyEnding: {
      reply: piAssistantId,
      words: (row) => {
        const message = fields(row.message);
        return nonempty(message.errorDisplayMessage)[0] ?? text(message.errorMessage);
      },
    },
    unseen: "the phase holds no reply that ended on an error for the notice to follow",
  };
}

function picture(operation: string, input: string): Check {
  return {
    ...words(
      "user picture",
      operation,
      "user",
      input,
      (row) =>
        textFrom("user", input)(row) &&
        blocks(fields(row.message).content).some((part) => part.type === "image")
    ),
    exactPart: PICTURE_PLACEHOLDER,
    picture: true,
  };
}

/** A picture line the driver writes at the bridge's inbox itself, which no record of the plugin's
 *  names: its whole event, words and `[image]`, under the stated unknown, where main drew it as
 *  the person's row. */
function unrecordedPicture(operation: string, input: string): Check {
  return {
    ...event(
      "user picture",
      operation,
      paneSenderNotRecorded,
      (row) =>
        textFrom("user", input)(row) &&
        blocks(fields(row.message).content).some((part) => part.type === "image"),
      claudeMessageBody,
      claudeSource
    ),
    baseline: "wrong source",
    baselinePersonId: oldClaudePersonId,
    marker: input,
    role: "user",
  };
}

/** Whether `row` is Claude Code's row of a person's Send with a picture, stored as `body`: a
 *  person's row that holds an image block, and whose text says the body's words. The picture
 *  crosses as that block, so the row's text may hold the picture's line or not, and both sides
 *  are read without it (`comparableLines`). */
export function pictureSendRow(row: TranscriptRow, body: string): boolean {
  if (row.type !== "user" || roleOf(row) !== "user") return false;
  const content = blocks(fields(row.message).content);
  const said = content.flatMap((part) => (part.type === "text" ? [text(part.text)] : []));
  return (
    content.some((part) => part.type === "image") &&
    comparableLines(said.join("\n")).join("\n") === comparableLines(body).join("\n")
  );
}

export async function post(
  base: string,
  route: string,
  body: Fields,
  signal: AbortSignal,
  headers: Record<string, string> = {}
) {
  const answer = await fetch(new URL(route, base), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json", ...headers },
    method: "POST",
    redirect: "error",
    signal: AbortSignal.any([signal, AbortSignal.timeout(15000)]),
  });
  if (!answer.ok) throw new Error(`${route}: HTTP ${answer.status}`);
  return fields(await answer.json());
}

/** A direct Envoy send to `runtime` from the driver's own agent, through the listener:
 *  `Reply <marker>-ACK. Do not call tools.` The listener answers the delivery's event id. */
export function envoySend(rig: Rig, runtime: Runtime, marker: string, signal: AbortSignal) {
  return post(
    rig.listener,
    "/v1/messages/send",
    {
      message: `Reply ${marker}-ACK. Do not call tools.`,
      source: "agent",
      source_session: "conversation-driver",
      target_session: runtime.id,
    },
    signal
  );
}

/** `envoySend` to an idle session, then the row the session wrote of it, which `seen` finds, and
 *  the turn it started settled. Answers the delivery's event id, or "" where the listener named
 *  none. */
export async function deliverEnvoy(
  rig: Rig,
  runtime: Runtime,
  marker: string,
  seen: (label: string, predicate: Selector) => Promise<TranscriptRow>,
  signal: AbortSignal
): Promise<string> {
  const { event_id } = await envoySend(rig, runtime, marker, signal);
  await seen(
    "the native Envoy delivery",
    (row) => roleOf(row) !== "assistant" && includes(row, marker)
  );
  await waitIdle(runtime, signal);
  return text(event_id);
}

/** Whether a row holds the Envoy card of delivery `eventId`: a text block with the card's own
 *  `  id: <eventId>` line, read a line at a time. */
export function holdsCard(row: TranscriptRow, eventId: string): boolean {
  return blocks(fields(row.message).content).some((part) =>
    text(part.text).split("\n").includes(`  id: ${eventId}`)
  );
}

/** The deliveries the bridge's log `log` names, in its order: how the bridge took each, and its
 *  log line, counted from 1 (`deliver` in packages/daemon/internal/claudebridge/bridge.go). */
function bridgeDeliveries(
  log: string
): { form: "starts a turn" | "waits for the next step"; line: number }[] {
  return log.split("\n").flatMap((entry, index) => {
    const form =
      /^\[claude-bridge\] Envoy delivery \S+ (starts a turn|waits for the next step)$/.exec(
        entry
      )?.[1];
    return form === "starts a turn" || form === "waits for the next step"
      ? [{ form, line: index + 1 }]
      : [];
  });
}

/** Send `message` to `runtime` as a `prompt` once it is idle, and wait for its `prompt_result`. */
export async function promptWhenIdle(runtime: Runtime, message: string, signal: AbortSignal) {
  await waitIdle(runtime, signal);
  await sendRpc(runtime, { message, type: "prompt" }, "prompt_result", signal);
}

/**
 * `promptWhenIdle` for a padding command. A turn can start between the idle read and the prompt,
 * and the runtime then refuses the prompt busy (`session_busy`) without taking it: the prompt
 * waits for idle again and is sent once more, and a second refusal fails with its own words.
 */
export async function padWhenIdle(runtime: Runtime, message: string, signal: AbortSignal) {
  try {
    await promptWhenIdle(runtime, message, signal);
  } catch (error) {
    if (!(error instanceof RpcRefused) || error.code !== "session_busy") throw error;
    await promptWhenIdle(runtime, message, signal);
  }
}

/** A wait of up to 60000 ms, under `label`, for the first row of a read of `journal`, kept by
 *  `scope`, that `predicate` selects. */
export function scopedSeen(
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  signal: AbortSignal
) {
  return (label: string, predicate: Selector) =>
    waitFor(label, async () => scope(await journal.read()).find(predicate), 60000, signal);
}

/** The rows a session wrote to push older rows out of its replay (`Report.padding`). */
type Padding = NonNullable<Report["padding"]>;

/**
 * Writes one visible Envoy card more than the replay keeps messages into Oh My Pi session
 * `runtime`, an RPC session or a terminal a person types at, with no turn, through the test
 * extension's `/conversation-history-cards`, each `<marker>-<n>`, so the session's replay holds
 * none of its rows before them. Answers the cards `scope` keeps, their characters and the replies
 * written after the first, which a caller requires none of.
 */
export async function padWithCards(
  runtime: Runtime | { submit(prompt: string): Promise<void> },
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  marker: string,
  signal: AbortSignal
): Promise<Padding> {
  const cards = AGENT_STREAM_LIMITS.historyMessages + 1;
  const command = `/conversation-history-cards ${cards} ${marker}`;
  if ("submit" in runtime) await runtime.submit(command);
  else await promptWhenIdle(runtime, command, signal);
  const card = (row: TranscriptRow) =>
    custom("envoy-message")(row) &&
    row.display === true &&
    text(row.content).startsWith(`${marker}-`);
  const rows = await waitFor(
    "the session's padding cards",
    async () => {
      const rows = scope(await journal.read());
      return rows.filter(card).length >= cards ? rows : undefined;
    },
    60000,
    signal
  );
  const written = rows.filter(card);
  const first = written[0]?.line ?? 0;
  return {
    rows: written.length,
    characters: written.reduce((sum, row) => sum + text(row.content).length, 0),
    modelCalls: rows.filter((row) => row.line > first && roleOf(row) === "assistant").length,
  };
}

/**
 * Sends Claude Code pane `runtime` one local `/effort` command more than the replay keeps
 * messages, none of which asks the model, so the session's replay holds none of its rows before
 * them. Each writes the echo of its line, which `main`'s view draws too, and its output, which the
 * head's view draws beside it. Answers those rows that `scope` keeps, their characters and the
 * replies written meanwhile, which a caller requires none of.
 */
export async function padWithEfforts(
  runtime: Runtime,
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  signal: AbortSignal
): Promise<Padding> {
  const commands = AGENT_STREAM_LIMITS.historyMessages + 1;
  await waitIdle(runtime, signal);
  const floor = (await journal.read()).length;
  // Each command moves the level, so none leaves it where it was.
  for (let index = 1; index <= commands; index++) {
    await padWhenIdle(runtime, `/effort ${index % 2 === 0 ? "medium" : "high"}`, signal);
  }
  const echo = (row: TranscriptRow) => includes(row, "<command-name>/effort</command-name>");
  const rows = await waitFor(
    "the padding commands' rows",
    async () => {
      const rows = scope(await journal.read()).filter((row) => row.line > floor);
      return rows.filter(echo).length >= commands ? rows : undefined;
    },
    60000,
    signal
  );
  // A command's output row names its echo as its parent (`commandOutput`).
  const echoes = new Set(rows.filter(echo).map((row) => text(row.uuid)));
  const written = rows.filter(
    (row) => echoes.has(text(row.uuid)) || echoes.has(text(row.parentUuid))
  );
  return {
    rows: written.length,
    characters: written.reduce((sum, row) => sum + customBody(row).join("\n").length, 0),
    modelCalls: rows.filter((row) => roleOf(row) === "assistant").length,
  };
}

// Each `!` command writes two rows the view draws, so half as many commands as one row more than
// the replay keeps messages push every older row out of it.
const terminalPadCommands = Math.ceil((AGENT_STREAM_LIMITS.historyMessages + 1) / 2);
/** The padding operation of a Claude Code terminal's earlier turns (`padWithBashCommands`). */
export const terminalPadOperation = `Claude Code terminal ${terminalPadCommands} ! commands`;
/** The padding operation of the Claude Code pane's earlier turns (`padWithEfforts`). */
const paneEffortsOperation = `Claude Code pane ${AGENT_STREAM_LIMITS.historyMessages + 1} /effort commands`;

/**
 * Submits `!` commands at Claude Code terminal `session`, `<marker>-<n>` each, until they hold one
 * row more than the replay keeps messages, so the session's replay holds none of its rows before
 * them: each writes two rows the view draws, the person's line and what it printed. The terminal's
 * settings turn off `respondToBashCommands`, so none asks the model. Answers those rows `scope`
 * keeps, their characters and the model calls `asked` counts meanwhile, which a caller requires
 * none of.
 */
export async function padWithBashCommands(
  session: { journal: Journal; submit(prompt: string): Promise<void> },
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  marker: string,
  asked: () => Promise<number>,
  signal: AbortSignal
): Promise<Padding> {
  const { historyMessages } = AGENT_STREAM_LIMITS;
  const before = await asked();
  const floor = (await session.journal.read()).length;
  const padded = (row: TranscriptRow) =>
    row.line > floor && row.type === "user" && messageBody(row).join("\n").startsWith("<bash-");
  for (let index = 1; index <= terminalPadCommands; index++) {
    const words = `${marker}-${index}`;
    await session.submit(`!printf '${words}'`);
    await waitFor(
      `! command output ${index}`,
      async () =>
        scope(await session.journal.read()).find(
          (row) =>
            padded(row) &&
            messageBody(row).join("\n").startsWith(`<bash-stdout>${words}</bash-stdout>`)
        ),
      60000,
      signal
    );
  }
  const written = scope(await session.journal.read()).filter(padded);
  if (written.length <= historyMessages) {
    throw new Error(
      `The padding commands wrote ${written.length} rows, no more than the replay keeps`
    );
  }
  return {
    rows: written.length,
    characters: written.reduce((sum, row) => sum + messageBody(row).join("\n").length, 0),
    modelCalls: (await asked()) - before,
  };
}

/**
 * Whether `first` is `revision` or an ancestor of it in the checkout `checkout`, so a build from
 * `revision` holds what `first` added. `what` names what that decides, in the failure where git
 * cannot place either revision.
 */
export async function builtFromOrAfter(
  revision: string,
  first: string,
  checkout: string,
  what: string,
  env: Record<string, string | undefined> = process.env
): Promise<boolean> {
  const child = Bun.spawn(["git", "-C", checkout, "merge-base", "--is-ancestor", first, revision], {
    env,
    stdin: "ignore",
    stdout: "ignore",
    stderr: "pipe",
  });
  const [status, err] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  if (status === 0) return true;
  if (status === 1) return false;
  throw new Error(
    `Cannot tell ${what}: git merge-base --is-ancestor ${first} ${revision} failed: ${err.trim()}`
  );
}

/**
 * Whether the sessions of plugins built from `revision` answer "Load earlier turns" with history
 * pages: whether `first`, the first revision whose sessions do, is `revision` or an ancestor of it
 * in the checkout `checkout`.
 */
export function servesHistoryPages(
  revision: string,
  first: string,
  checkout: string,
  env: Record<string, string | undefined> = process.env
): Promise<boolean> {
  return builtFromOrAfter(
    revision,
    first,
    checkout,
    `whether ${revision} answers history pages`,
    env
  );
}

/**
 * c-shown-local step 4 for one session's `phases`, as their checks judged them: `pad` writes more
 * rows the view draws than the replay keeps messages, none of them a turn unless `scriptedTurns`
 * says a scripted loopback provider answers the padding's own prompts, and the view on session
 * `id`, opened only then, must draw no case in its opening replay and each from the pages "Load
 * earlier turns" reads back to the session's start, once, under its sender, in transcript order,
 * live and after a reload. Each case fails with its own phase's failed native operation, and every
 * report with a failed padding, whose rows the `earlier turns` report records. A host that answers
 * no history page (`historyOffered` false) draws no case there (`earlierTurnsCases`).
 */
export async function earlierTurnsPhase({
  view,
  id,
  journal,
  scope,
  phase,
  phases,
  padOperation,
  pad,
  baseline,
  historyOffered = true,
  globalPrivateValues,
  scriptedTurns = false,
}: {
  view: ConversationPage;
  id: string;
  journal: Journal;
  scope: (rows: TranscriptRow[]) => TranscriptRow[];
  phase: string;
  phases: readonly JudgedPhase[];
  padOperation: string;
  pad: () => Promise<Padding>;
  baseline: boolean;
  historyOffered?: boolean;
  /** The guards of the phases' own checks, kept over every frame and the whole page. */
  globalPrivateValues?: readonly string[];
  scriptedTurns?: boolean;
}): Promise<Report[]> {
  const taken = earlierTurnsCases(phases, historyOffered);
  let padding: Padding | undefined;
  let padFailed: string | undefined;
  try {
    padding = await pad();
    if (!scriptedTurns && padding.modelCalls > 0) throw new Error("A padding row started a turn");
  } catch (error) {
    padFailed = recordFailure(new Map(), phase, padOperation, error, view.signal);
  }
  await view.open(id);
  const result = await checkPhase({
    baseline,
    globalPrivateValues,
    historyOffered,
    journal,
    mode: "replay",
    pages: earlierPresses,
    phase,
    scope,
    view,
    cases: taken.map(({ check }) => check),
  });
  for (const [index, report] of result.entries()) {
    if (report.kind === "earlier turns") report.padding = padding;
    const failed = (index < taken.length ? taken[index]?.failed : undefined) ?? padFailed;
    if (failed === undefined) continue;
    report.failures.push(`native operation: ${failed}`);
    delete report.verdict;
  }
  return result;
}

/** The inputs Oh My Pi holds for its running turn in its steering queue, as `get_state` says. */
export function steeringQueue(state: Fields): string[] {
  const queue = fields(state.queuedMessages).steering;
  return Array.isArray(queue) ? queue.map(text) : [];
}

/**
 * A FIFO `name` in `directory`, open on the driver's side: a foreground Bash call that reads a line
 * from it (`read -r _ < ./<name>`) is held until the driver writes one to `handle`. Unlink `path`
 * before closing `handle`, so a read already open sees end of file and a later one finds no FIFO.
 */
export async function holdGate(
  directory: string,
  name: string
): Promise<{ path: string; handle: FileHandle }> {
  const path = join(directory, name);
  if (Bun.spawnSync(["mkfifo", path]).exitCode !== 0) {
    throw new Error("Could not create a held Bash release FIFO");
  }
  return { path, handle: await open(path, "r+") };
}

async function addAnswer(rig: Rig, signal: AbortSignal): Promise<void> {
  const config = fields(await Bun.file(join(rig.pi.home, "home/.config/legion/envoy.json")).json());
  const token = text(fields(config.dispatch).token);
  if (!token || fields(config.dispatch).serverUrl !== rig.url)
    throw new Error("No local Dispatch agent identity");
  const response = await post(
    rig.url,
    `/api/v1/issues/${rig.issue}/asks`,
    {
      actor: { id: rig.pi.id, kind: "session" },
      asked_of: rig.person,
      options: [{ label: "Use blue" }, { label: "Use green" }],
      question: "Which fixture color?",
    },
    signal,
    { Authorization: `Bearer ${token}` }
  );
  const id = text(response.id);
  if (!id) throw new Error("The local Dispatch ask has no ID");
  const headers = { "X-Dispatch-User": rig.person };
  await post(
    rig.url,
    `/api/v1/asks/${encodeURIComponent(id)}/answer`,
    {
      expected_edited_at: null,
      selected: ["Use blue"],
      text: DISPATCH_ANSWER,
    },
    signal,
    headers
  );
}

const prewalkOperation = "Pi /prewalk plan nudge";
const vibeFirstOperation = "Pi Vibe first enabled prompt";
const vibeSecondOperation = "Pi Vibe second enabled prompt";
const modesOffOperation = "Pi prompt with both native modes off";
const piModeOrder = [
  { kind: "user", operation: prewalkOperation, input: piModePrompts.prewalk },
  { kind: "prewalk-plan", operation: prewalkOperation, input: piModePrompts.prewalk, ordinal: 0 },
  {
    kind: "vibe-mode-context",
    operation: vibeFirstOperation,
    input: piModePrompts.vibeFirst,
    ordinal: 0,
  },
  { kind: "user", operation: vibeFirstOperation, input: piModePrompts.vibeFirst },
  {
    kind: "vibe-mode-context",
    operation: vibeSecondOperation,
    input: piModePrompts.vibeSecond,
    ordinal: 1,
  },
  { kind: "user", operation: vibeSecondOperation, input: piModePrompts.vibeSecond },
  { kind: "user", operation: modesOffOperation, input: piModePrompts.disabled },
] as const;

function piModeChecks(log: TranscriptRow[], session: string): Check[] {
  const observed = log.filter((row) => row.session === session);
  const admissions = observed.filter((row) => row.kind === "user" || isPiModeKind(row.kind));
  const valid =
    admissions.length === piModeOrder.length &&
    piModeOrder.every(({ kind, input }, index) => {
      const row = admissions[index];
      return (
        row?.kind === kind &&
        typeof row.bodyLength === "number" &&
        row.bodyLength > 0 &&
        text(row.bodyDigest) !== "" &&
        typeof row.timestamp === "number" &&
        (kind === "user" || text(row.prefixDigest) !== "") &&
        (kind !== "user" || row.bodyDigest === digest(input))
      );
    }) &&
    admissions[2]?.bodyDigest === admissions[4]?.bodyDigest;
  return piModeOrder.map((step, index): Check => {
    const { kind, operation, input } = step;
    const admission = valid ? admissions[index] : undefined;
    if (kind === "user") {
      const control = {
        ...words("native mode user input", operation, "user", input, (row) =>
          exactUserText(row, input)
        ),
        id: piPersonId,
        nativeOrder: admission?.line,
        personText: input,
      };
      if (input !== piModePrompts.disabled) return control;
      return {
        ...control,
        kind: "post-mode user input",
        hook: async (rows) => {
          const prompt = control.select?.(rows);
          const turn = text(prompt?.id);
          const turnTimestamp = fields(prompt?.message).timestamp;
          const promptDigest = digest(input);
          if (
            !turn ||
            typeof turnTimestamp !== "number" ||
            turnTimestamp !== admission?.timestamp
          ) {
            return undefined;
          }
          const requests = observed.flatMap((row) => {
            if (
              row.kind !== "provider context" ||
              row.timestamp !== turnTimestamp ||
              row.promptDigest !== promptDigest ||
              typeof row.request !== "number" ||
              typeof row.modeInputs !== "number" ||
              typeof row.displayMetadataInputs !== "number" ||
              !Array.isArray(row.bodyMatches)
            ) {
              return [];
            }
            return [
              {
                bodyMatches: row.bodyMatches.map(text),
                displayMetadataInputs: row.displayMetadataInputs,
                modeInputs: row.modeInputs,
                request: row.request,
              },
            ];
          });
          if (requests.length === 0) return undefined;
          return {
            displayRecordIds: rows.filter(custom(piModeEntry)).map((row) => text(row.id)),
            kind: "post-mode context hook",
            modelJournalEntries: rows.filter(
              (row) =>
                (row.type === "custom_message" && isPiModeKind(row.customType)) ||
                (row.type === "message" && isPiModeKind(fields(row.message).customType))
            ).length,
            promptDigest,
            requests,
            session,
            turn,
            turnTimestamp,
          };
        },
      };
    }
    const anchor = valid ? admissions[kind === "prewalk-plan" ? index - 1 : index + 1] : undefined;
    return {
      baseline: "missing",
      eventBody: (row) => nonempty(fields(row.data).text),
      foldInitially: kind === "vibe-mode-context",
      hook: async (rows) => {
        const turnTimestamp = anchor?.timestamp;
        const bodyLength = admission?.bodyLength;
        const timestamp = admission?.timestamp;
        if (
          !admission ||
          !anchor ||
          typeof turnTimestamp !== "number" ||
          typeof bodyLength !== "number" ||
          typeof timestamp !== "number"
        ) {
          return undefined;
        }
        const turn = rows.find(
          (row) => exactUserText(row, input) && fields(row.message).timestamp === turnTimestamp
        );
        const id = text(turn?.id);
        if (!id) return undefined;
        return {
          bodyDigest: text(admission.bodyDigest),
          bodyLength,
          kind: "native message_end",
          prefixDigest: text(admission.prefixDigest),
          mode: kind,
          position: admission.line,
          session,
          timestamp,
          turn: id,
          turnTimestamp,
          userPosition: anchor.line,
        };
      },
      id: piSource,
      kind,
      nativeOrder: admission?.line,
      operation,
      select: (rows) => {
        // Equal-text Vibe admissions are paired with distinct append IDs in occurrence order.
        const row = rows.filter(
          (item) =>
            item.type === "custom" && custom(piModeEntry)(item) && fields(item.data).kind === kind
        )[step.ordinal];
        const body = text(fields(row?.data).text);
        return row && text(row.id) && body && digest(body) === admission?.bodyDigest
          ? row
          : undefined;
      },
      source: "Oh My Pi runtime",
      testId: user,
    };
  });
}

/** The rows `/conversation-custom-events` gives the session: one per recorded custom kind, each
 *  under its sender with its words, and the instruction-section notice, which no reader sees. */
function piCustomChecks(customOperation: string): Check[] {
  return [
    ...piCustomKinds.map((kind) => {
      const expected = piCustomWords(kind);
      return {
        ...event(
          kind === "skill-prompt" ? "skill-prompt (agent)" : kind,
          customOperation,
          piCustomSources[kind],
          (row) => {
            const message = row.type === "custom_message" ? row : fields(row.message);
            if (message.customType !== kind) return false;
            const details = fields(message.details);
            const rawFixture = `${piRawMarker}${kind}`;
            if (kind === "irc:incoming") {
              return (
                details.id === rawFixture &&
                details.from === piIrcSender &&
                details.message === expected[0] &&
                text(message.content).startsWith("<irc>")
              );
            }
            return (
              details.rawFixture === rawFixture &&
              (kind !== "skill-prompt" || message.attribution === "agent") &&
              (kind !== "collab-prompt" ||
                (message.attribution === "user" && details.from === piCollabSender)) &&
              JSON.stringify(customBody(row)) === JSON.stringify(expected)
            );
          },
          kind === "irc:incoming" ? () => expected : customBody
        ),
        foldLong: kind === "eval-state-context",
        marker: expected[0]?.split("\n", 1)[0],
        role: "user" as const,
      };
    }),
    {
      ...words(
        "instruction-section-notice",
        customOperation,
        "user",
        piInstructionMarker,
        (row) =>
          custom("instruction-section-notice")(row) &&
          row.type === "custom_message" &&
          row.display === false &&
          row.content === piInstructionMarker &&
          text(row.id) !== ""
      ),
      baseline: "withheld",
      id: piSource,
    },
  ];
}

/** Record that `operation` of `phase` failed, and say so, unless the run itself was stopped,
 *  which `signal` then throws. Answers the status it recorded. */
export function recordFailure(
  failures: Map<string, string>,
  phase: string,
  operation: string,
  error: unknown,
  signal: AbortSignal
): string {
  signal.throwIfAborted();
  const status = failureStatus(error);
  failures.set(operation, status);
  console.error(`${phase} / ${operation}: ${status}`);
  return status;
}

/**
 * c-shown-local's regular cases, on the stack's Oh My Pi session and Claude Code pane. With
 * `main`'s view beside the page (`ConversationPage.beside`), each case is judged against `main`'s
 * drawing of the same sessions rather than its baseline expectation (`checkPhase`).
 */
export async function scenarios(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean
): Promise<Report[]> {
  const reports: Report[] = [];
  const { signal } = view;
  const rpc = (runtime: Runtime, command: Fields, completion?: string) =>
    sendRpc(runtime, command, completion, signal);
  const idle = (runtime: Runtime) => waitIdle(runtime, signal);
  let runtime = rig.pi;
  let journal = new Journal(runtime.transcript);
  let runtimeName: "pi" | "cc" = "pi";
  let phase = "";
  const sends = new Map<string, StoredSend>();
  let caseFloor = 0;
  const failures = new Map<string, string>();
  const attempt = async (operation: string, action: () => Promise<unknown>) => {
    signal.throwIfAborted();
    try {
      await action();
    } catch (error) {
      recordFailure(failures, phase, operation, error, signal);
    }
  };
  // The phases of the session the cases run on now, as their checks judged them.
  let judgedPhases: JudgedPhase[] = [];
  const check = async (cases: Check[], mode: "frame" | "replay" = "frame") => {
    const name = runtimeName;
    const id = runtime.id;
    const floor = caseFloor;
    const scope = (rows: TranscriptRow[]) => only(name, rows, id).filter((row) => row.line > floor);
    const result = await checkPhase({
      baseline,
      journal,
      mode,
      phase,
      scope,
      view,
      cases,
    });
    for (const row of result) {
      const failed = failures.get(row.operation);
      if (failed) {
        row.failures.push(`native operation: ${failed}`);
        delete row.verdict;
      }
    }
    reports.push(...result);
    // The rows this check read, which its cases select from again in the earlier turns.
    const ceiling = (await journal.read()).length;
    judgedPhases.push({
      cases,
      failed: new Map(failures),
      scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
    });
    failures.clear();
  };
  /** The phases of the session the cases ran on, judged again once their rows are older than its
   *  replay (c-shown-local step 4, `earlierTurnsPhase`). */
  const earlierTurns = async (label: string, padOperation: string, pad: () => Promise<Padding>) => {
    const phases = judgedPhases;
    judgedPhases = [];
    failures.clear();
    phase = `${label}, Load earlier turns`;
    reports.push(
      ...(await earlierTurnsPhase({
        view,
        id: runtime.id,
        journal,
        scope: (rows) => only(runtimeName, rows, runtime.id),
        phase,
        phases,
        padOperation,
        pad,
        baseline,
      }))
    );
  };
  const cardsOperation = `Pi ${AGENT_STREAM_LIMITS.historyMessages + 1} visible Envoy cards with no turn`;
  const arm = async (name: string) => {
    phase = name;
    signal.throwIfAborted();
    view.clearCapture();
    caseFloor = (await journal.read()).length;
  };
  const piPrompt = async (message: string, images?: Fields[]) => {
    await idle(rig.pi);
    return rpc(rig.pi, { images, message, type: "prompt" }, "prompt_result");
  };
  const seen = (label: string, predicate: Selector, ms = 60000) =>
    waitFor(
      label,
      async () =>
        only(runtimeName, await journal.read(), runtime.id).find(
          (row) => row.line > caseFloor && predicate(row)
        ),
      ms,
      signal
    );
  const send = async (marker: string, picture?: ComposerPicture) => {
    const stored = await view.send(`Reply ${marker}-ACK. Do not call tools.`, "history", {
      picture,
    });
    sends.set(marker, stored);
    try {
      await seen("the answer to Dispatch Send", textFrom("assistant", `${marker}-ACK`));
    } finally {
      sends.set(marker, { ...stored, watch: await view.endSendWatch() });
    }
    await idle(runtime);
  };
  const dispatchSend = (operation: string, marker: string): Check => {
    const stored = sends.get(marker);
    return {
      ...words(
        "Dispatch Send",
        operation,
        "user",
        marker,
        (row) =>
          stored !== undefined &&
          exactUserText(row, stored.body) &&
          (runtimeName !== "pi" || fields(row.message).tag === stored.id)
      ),
      dispatch: stored,
    };
  };
  // A picture Send's frame must carry the parts of the session's own row (`eventBody`, which
  // `assess` reads for a Send): its text, then the `[image]` its image block became.
  const pictureSend = (operation: string, marker: string): Check => {
    const stored = sends.get(marker);
    return {
      ...words(
        "user picture (Dispatch Send)",
        operation,
        "user",
        marker,
        (row) => stored !== undefined && pictureSendRow(row, stored.body)
      ),
      dispatch: stored,
      eventBody: messageBody,
      picture: true,
    };
  };

  await view.open(rig.pi.id);
  await arm("Oh My Pi native inputs");
  await attempt("Dispatch ask and answer", () => addAnswer(rig, signal));
  await attempt("Pi shell RPC", async () => {
    await rpc(rig.pi, {
      command: "printf CONVERSATION-SHELL-EXCLUDED",
      excludeFromContext: true,
      type: "bash",
    });
    await rpc(rig.pi, {
      command: "printf CONVERSATION-SHELL-INCLUDED",
      excludeFromContext: false,
      type: "bash",
    });
  });
  await attempt("Pi /conversation-python", () => piPrompt("/conversation-python"));
  const piFileInput =
    "Read @./conversation-mention.txt as context, but do not repeat it. Reply CONVERSATION-PI-REPLY only.";
  await attempt("Pi /conversation-context and @file input", async () => {
    await piPrompt("/conversation-context CONVERSATION-CTX");
    await piPrompt(piFileInput);
  });
  const hookLog = new Journal(join(rig.pi.home, "cwd/conversation-dispatch-seen"));
  const piImage = "CONVERSATION-PI-IMAGE: reply with OK only.";
  await attempt("Pi image input", () =>
    piPrompt(piImage, [{ data: fixturePng, mimeType: "image/png", type: "image" }])
  );
  await attempt("Pi /conversation-developer", async () => {
    await piPrompt("/conversation-developer");
    await idle(rig.pi);
  });
  await attempt("Pi /conversation-roster", async () => {
    const state = await rpc(rig.pi, { type: "get_state" });
    const model = fields(state.model);
    // The host sends roster notices after a prefix-binding model has used its current roster.
    await rpc(rig.pi, {
      modelId: "claude-fable-5-1",
      provider: "anthropic",
      type: "set_model",
    });
    try {
      await piPrompt("Reply CONVERSATION-PI-ROSTER-BEFORE only. Do not call tools.");
      await piPrompt("/conversation-roster");
      await piPrompt("Reply CONVERSATION-PI-ROSTER-ACK only. Do not call tools.");
    } finally {
      await rpc(rig.pi, {
        modelId: model.id,
        provider: model.provider,
        type: "set_model",
      });
    }
  });
  await attempt("Pi native thinking level", async () => {
    await rpc(rig.pi, { level: "medium", type: "set_thinking_level" });
    try {
      await piPrompt("Work out 17 times 19, then reply CONVERSATION-PI-REASONING and the number.");
    } finally {
      await rpc(rig.pi, { level: "off", type: "set_thinking_level" });
    }
  });
  const piBg = "Pi native async Bash";
  const piBgStarted = "CONVERSATION-PI-BACKGROUND-STARTED";
  const piBgReply = "CONVERSATION-PI-BACKGROUND-ACK";
  const piBgOutput = "CONVERSATION-PI-BACKGROUND";
  const piBgFifo = "local-background-release";
  const piBgCommand = `read -r _ < ./${piBgFifo}; printf ${piBgOutput}`;
  let backgroundJob = "";
  let backgroundStart: TranscriptRow | undefined;
  const piBgResult: Selector = (row) => {
    if (!backgroundJob || !custom("async-result")(row) || row.type !== "custom_message") {
      return false;
    }
    const completed = `Background job ${backgroundJob} (${piBgCommand}) has completed. Resume your work using the result below.`;
    // The pinned Bash tool reports wall time in the body only at one second or more.
    const notice = text(row.content).replace(
      /\n\nWall time: \d+\.\d{2} seconds(?=\n<\/system-notice>$)/u,
      ""
    );
    return (
      blocks(fields(row.details).jobs).some(
        (job) =>
          job.jobId === backgroundJob &&
          job.type === "bash" &&
          job.status === "completed" &&
          job.label === piBgCommand
      ) && notice === `<system-notice>\n${completed}\n${piBgOutput}\n</system-notice>`
    );
  };
  await attempt(piBg, async () => {
    const path = join(rig.pi.home, "cwd", piBgFifo);
    if (Bun.spawnSync(["mkfifo", path]).exitCode !== 0) {
      throw new Error("Could not create the background Bash release FIFO");
    }
    const gate = await open(path, "r+");
    try {
      await piPrompt(
        `Call the bash tool once with async true and exact command \`${piBgCommand}\`. When the call returns its job ID, reply ${piBgStarted} only and stop your turn. After the runtime delivers its result in a later turn, reply ${piBgReply} only. Do not poll.`
      );
      const call = await seen(
        "the gated native Bash call",
        (row) => {
          const id = bashCall(row, "pi", piBgCommand);
          return (
            id !== "" &&
            blocks(fields(row.message).content).some(
              (part) => part.id === id && fields(part.arguments).async === true
            )
          );
        },
        12000
      );
      const callId = bashCall(call, "pi", piBgCommand);
      const started = await seen(
        "the gated call's native job ID",
        (row) => row.line > call.line && bashResult(row, "pi", callId),
        12000
      );
      const job = fields(fields(fields(started.message).details).async);
      if (job.state !== "running" || job.type !== "bash" || text(job.jobId) === "") {
        throw new Error("The native Bash call did not return a running job ID");
      }
      backgroundJob = text(job.jobId);
      const firstReply = await seen(
        "the first reply while the Bash job is still gated",
        (row) => row.line > started.line && row.type === "message" && roleOf(row) === "assistant",
        12000
      );
      if (!exactPiReply(firstReply, piBgStarted)) {
        throw new Error("The first reply did not exactly acknowledge the gated Bash job");
      }
      backgroundStart = firstReply;
      if ((await journal.read()).some(piBgResult)) {
        throw new Error("The matching Bash result arrived before FIFO release");
      }
      // prompt_result is the first turn's yield. The session itself cannot settle until the job exits.
      await gate.writeFile("release\n", { signal });
      const result = await seen(
        "the exact native Bash result after FIFO release",
        (row) => row.line > firstReply.line && piBgResult(row)
      );
      await seen(
        "the exact reply after the matching native Bash result",
        (row) => row.line > result.line && exactPiReply(row, piBgReply)
      );
    } finally {
      await gate.close();
    }
    await idle(rig.pi);
  });
  await attempt("Dispatch Send to Pi", () => send("CONVERSATION-PI-DISPATCH"));
  await attempt("Envoy direct send to Pi", () =>
    deliverEnvoy(rig, rig.pi, "CONVERSATION-PI-ENVOY", seen, signal)
  );
  await check([
    words(
      "user input",
      "Pi /conversation-context and @file input",
      "user",
      "@./conversation-mention.txt",
      textFrom("user", piFileInput)
    ),
    picture("Pi image input", piImage),
    {
      ...words(
        "assistant response",
        "Pi /conversation-context and @file input",
        "assistant",
        "CONVERSATION-PI-REPLY"
      ),
      id: piAssistantId,
      select: (rows) => answerTo(rows, piFileInput, "CONVERSATION-PI-REPLY"),
    },
    {
      ...words(
        "assistant reasoning",
        "Pi native thinking level",
        "assistant",
        "CONVERSATION-PI-REASONING",
        (row) =>
          textFrom("assistant", "CONVERSATION-PI-REASONING")(row) &&
          blocks(fields(row.message).content).some((part) => part.type === "thinking")
      ),
      id: piAssistantId,
      reasoning: true,
    },
    ...tools(piBg, "pi", piBgCommand),
    {
      ...words(
        "visible Envoy card",
        "Envoy direct send to Pi",
        "user",
        "CONVERSATION-PI-ENVOY",
        (row) =>
          custom("envoy-message")(row) &&
          row.display === true &&
          includes(row, "CONVERSATION-PI-ENVOY")
      ),
      source: envoySource,
      id: (row) => `c${Date.parse(text(row.timestamp))}:${text(fields(row.details).envoyCard)}`,
      piCard: true,
      // The real direct Send has a plain one-line summary and no separate message payload.
      eventBody: (row) => envoyBody(row.content),
    },
    {
      ...words("reply before background result", piBg, "assistant", piBgStarted),
      exactPart: piBgStarted,
      id: piAssistantId,
      select: (rows) => rows.find((row) => row.line === backgroundStart?.line),
    },
    dispatchSend("Dispatch Send to Pi", "CONVERSATION-PI-DISPATCH"),
    event(
      "hidden Envoy card",
      "Pi /conversation-context and @file input",
      "Envoy notice",
      (row) =>
        custom("envoy-message")(row) &&
        row.display === false &&
        includes(row, "CONVERSATION-CTX-ENVOY-HIDDEN"),
      customBody
    ),
    event("background result", piBg, "Oh My Pi background result", piBgResult, customBody),
    {
      ...words("reply to background result", piBg, "assistant", piBgReply),
      exactPart: piBgReply,
      id: piAssistantId,
      // A reply before the journal's result can repeat the instruction without answering it.
      select: (rows) => {
        const result = rows.find(piBgResult);
        return result && rows.find((row) => row.line > result.line && exactPiReply(row, piBgReply));
      },
    },
    event(
      "runtime tool roster notice",
      "Pi /conversation-roster",
      "Oh My Pi tool roster notice",
      custom("tool-roster-notice"),
      customBody
    ),
    event(
      "plug-in context (visible)",
      "Pi /conversation-context and @file input",
      "Oh My Pi plug-in or hook context",
      (row) => custom("conversation-fixture")(row) && row.display === true,
      customBody
    ),
    event(
      "plug-in context (hidden)",
      "Pi /conversation-context and @file input",
      "Oh My Pi plug-in or hook context",
      (row) => custom("conversation-fixture")(row) && row.display === false,
      customBody
    ),
    event(
      "workspace recreation notice",
      "Pi /conversation-context and @file input",
      "Legion workspace notice",
      custom("legion-workspace-recreated"),
      customBody
    ),
    event(
      "Dispatch ask reminder",
      "Pi /conversation-context and @file input",
      "Envoy Dispatch ask reminder",
      custom("dispatch-ask-reminder"),
      customBody
    ),
    event(
      "developer context",
      "Pi /conversation-developer",
      "Oh My Pi developer context",
      (row) => roleOf(row) === "developer" && includes(row, "CONVERSATION-DEVELOPER-PRIVATE"),
      messageBody
    ),
    event(
      "shell execution",
      "Pi shell RPC",
      "Oh My Pi shell execution",
      (row) => roleOf(row) === "bashExecution" && fields(row.message).excludeFromContext !== true,
      executionBody
    ),
    event(
      "Python execution",
      "Pi /conversation-python",
      "Oh My Pi Python execution",
      roleIs("pythonExecution"),
      executionBody
    ),
    event(
      "file mention",
      "Pi /conversation-context and @file input",
      "Oh My Pi file mention",
      roleIs("fileMention"),
      fileBody
    ),
    event(
      "context notes",
      "Pi /conversation-context and @file input",
      "Oh My Pi context notes",
      custom("experimental_context_notes"),
      (row) => nonempty(fields(row.data).text)
    ),
    event(
      "Dispatch answers context",
      "Dispatch ask and answer",
      DISPATCH_ANSWERS_SOURCE,
      (row) => {
        const parts = fields(row.data).blocks;
        return (
          custom("envoy-answers-sent")(row) &&
          Array.isArray(parts) &&
          parts.some((part) => text(part).includes(DISPATCH_ANSWER))
        );
      },
      (row) => {
        const parts = fields(row.data).blocks;
        return Array.isArray(parts) ? nonempty(parts.join("\n\n")) : undefined;
      }
    ),
    {
      baseline: "missing",
      kind: "Dispatch skill context",
      operation: "Pi /conversation-context and @file input",
      source: "Envoy Dispatch instructions",
      testId: user,
      id: "e:omp:dispatch-first",
      select: (rows) => rows.find(custom("envoy-dispatch-first")),
      eventBody: (row) => {
        const body = text(fields(row.data).content);
        return body.startsWith("<dispatch-first-skill>") ? [body] : undefined;
      },
      hook: async (rows) => {
        const input = rows.find(textFrom("user", piFileInput));
        const turn = text(input?.id);
        const timestamp = fields(input?.message).timestamp;
        if (!turn || typeof timestamp !== "number" || timestamp <= 0) return undefined;
        const observed = (await hookLog.read()).find(
          (row) => row.session === rig.pi.id && row.turn === timestamp
        );
        const bodyDigest = text(observed?.bodyDigest);
        if (typeof observed?.request !== "number" || bodyDigest === "") return undefined;
        if (!baseline) {
          const marker = rows.find(custom("envoy-dispatch-first"));
          const body = text(fields(marker?.data).content);
          if (digest(body) !== bodyDigest) return undefined;
        }
        return {
          kind: "context hook",
          request: observed.request,
          session: rig.pi.id,
          turn,
          bodyDigest,
        };
      },
    },
    event(
      "date and directory reminder",
      "Pi /conversation-context and @file input",
      "Oh My Pi date and directory reminder",
      custom("date-cwd-reminder"),
      (row) => nonempty(fields(row.data).reminder)
    ),
  ]);

  await arm("Oh My Pi Send during a running turn");
  const heldOperation = "Dispatch Send during a running Pi turn";
  const heldMarker = "CONVERSATION-PI-BUSY-SEND";
  const heldReply = `${heldMarker}-ACK`;
  // One paragraph taller than the live view's viewport, so the reader can stand inside the
  // pending Send while rows are drawn above it.
  const heldContext = Array.from(
    { length: 96 },
    (_, index) =>
      `Reader context ${index + 1}: this sentence only makes the message tall and needs no answer.`
  ).join(" ");
  const heldBody = `${heldContext} Reply ${heldReply}. Do not call tools.`;
  const heldSecondOutput = "CONVERSATION-PI-HELD-SECOND";
  const heldFifos = ["local-held-first", "local-held-second"];
  const heldFirst = `read -r _ < ./${heldFifos[0]}; printf CONVERSATION-PI-HELD-FIRST`;
  const heldSecond = `read -r _ < ./${heldFifos[1]}; printf ${heldSecondOutput}`;
  const held: HeldTurnWitness = {
    firstCallId: "",
    lines: { firstResult: 0, reply: 0, secondCall: 0, send: 0, steer: 0 },
    steer: `Call the bash tool once with exact command \`${heldSecond}\`. Do not reply before it returns.`,
    steering: [],
    streaming: false,
  };
  await attempt(heldOperation, async () => {
    await idle(rig.pi);
    const { interruptMode, steeringMode } = await rpc(rig.pi, { type: "get_state" });
    if (typeof interruptMode !== "string" || typeof steeringMode !== "string") {
      throw new Error("Pi did not report its interrupt and steering modes");
    }
    // In the default mode a queued steer moves a foreground Bash call to the background at once.
    // A run copies the mode when it starts.
    await rpc(rig.pi, { mode: "wait", type: "set_interrupt_mode" });
    const heldPaths = heldFifos.map((fifo) => join(rig.pi.home, "cwd", fifo));
    const gates: FileHandle[] = [];
    let prompt: Promise<Fields> | undefined;
    let stored: StoredSend | undefined;
    // The operation's own failure first, then each cleanup step's. The first one is thrown.
    const errors: unknown[] = [];
    try {
      // One queued input per tool-batch boundary, so the Send waits behind the steer.
      if (steeringMode !== "one-at-a-time") {
        await rpc(rig.pi, { mode: "one-at-a-time", type: "set_steering_mode" });
      }
      for (const fifo of heldFifos) {
        gates.push((await holdGate(join(rig.pi.home, "cwd"), fifo)).handle);
      }
      const [firstGate, secondGate] = gates;
      prompt = rpc(
        rig.pi,
        {
          message: `Call the bash tool once with exact command \`${heldFirst}\`. Do not reply before it returns.`,
          type: "prompt",
        },
        "prompt_result"
      );
      // Awaited at the end, or in the cleanup after an earlier failure.
      void prompt.catch(() => undefined);
      const call = await seen(
        "the held first Bash call",
        (row) => bashCall(row, "pi", heldFirst) !== ""
      );
      held.firstCallId = bashCall(call, "pi", heldFirst);
      const firstDone = (row: TranscriptRow) => bashResult(row, "pi", held.firstCallId);
      if (
        (await rpc(rig.pi, { type: "get_state" })).isStreaming !== true ||
        (await journal.read()).some(firstDone)
      ) {
        throw new Error("The first Bash call was not held in a running turn");
      }
      // Read the journal after the state, so the state saw the first Bash call still running.
      const queued = (what: string, want: string[]) =>
        waitFor(
          what,
          async () => {
            const state = await rpc(rig.pi, { type: "get_state" });
            if ((await journal.read()).some(firstDone)) {
              throw new Error("The first Bash call ended before the Send was queued");
            }
            return JSON.stringify(steeringQueue(state)) === JSON.stringify(want)
              ? state
              : undefined;
          },
          30000,
          signal
        );
      await rpc(rig.pi, { message: held.steer, type: "steer" });
      await queued("the steer in Pi's steering queue", [held.steer]);
      stored = await view.send(heldBody, "inside-send");
      sends.set(heldMarker, stored);
      const { id, body } = stored;
      const state = await queued("the steer, then the Send, in Pi's steering queue", [
        held.steer,
        body,
      ]);
      held.streaming = state.isStreaming === true;
      held.steering = steeringQueue(state);
      const tagged = (row: TranscriptRow) => fields(row.message).tag === id;
      if (!held.streaming || (await journal.read()).some((row) => firstDone(row) || tagged(row))) {
        throw new Error("The session took the Send before the first Bash call ended");
      }
      // The head's place for the pending Send, which neither the baseline's viewer nor a web
      // older than event rows, which keeps its own place for a Send, is held to.
      const placesSend = !baseline && !view.olderDispatch;
      if (placesSend) {
        // Released only once the reader stands inside the pending Send after Dispatch accepted
        // it, so the rows the release draws come in above a reader inside the Send.
        await waitFor(
          "the reader's place inside the pending Send after Dispatch accepted it",
          async () => ((await view.readSendWatch()).afterLand ? true : undefined),
          15000,
          signal
        );
      }
      const drawn = placesSend ? (await view.readSendWatch()).count : 0;
      await firstGate.writeFile("release\n", { signal });
      const result = await seen(
        "the held first Bash call's result",
        (row) => row.line > call.line && firstDone(row)
      );
      held.lines.firstResult = result.line;
      const steered = await seen(
        "the steer after the first Bash result",
        (row) => row.line > result.line && exactUserText(row, held.steer)
      );
      held.lines.steer = steered.line;
      const secondCall = await seen(
        "the second Bash call after the steer",
        (row) => row.line > steered.line && bashCall(row, "pi", heldSecond) !== ""
      );
      held.lines.secondCall = secondCall.line;
      const secondId = bashCall(secondCall, "pi", heldSecond);
      if (placesSend) {
        await waitFor(
          "a row drawn above the pending Send and checked against the reader's place inside it",
          async () => ((await view.readSendWatch(drawn)).checkedAbove ? true : undefined),
          15000,
          signal
        );
      }
      const busy = await rpc(rig.pi, { type: "get_state" });
      if (
        busy.isStreaming !== true ||
        !steeringQueue(busy).includes(body) ||
        (await journal.read()).some((row) => tagged(row) || bashResult(row, "pi", secondId))
      ) {
        throw new Error("The session took the Send before the second Bash call ended");
      }
      await secondGate.writeFile("release\n", { signal });
      const taken = await seen(
        "the Send after the second Bash result",
        (row) => row.line > secondCall.line && tagged(row) && exactUserText(row, body)
      );
      held.lines.send = taken.line;
      const reply = await seen(
        "the exact reply to the Send",
        (row) => row.line > taken.line && exactPiReply(row, heldReply)
      );
      held.lines.reply = reply.line;
      await prompt;
    } catch (error) {
      errors.push(error);
    }
    // Every cleanup step runs even when the operation or an earlier step failed.
    const cleanup = async (step: () => Promise<unknown>) => {
      try {
        await step();
      } catch (error) {
        errors.push(error);
      }
    };
    await cleanup(async () => {
      if (stored) sends.set(heldMarker, { ...stored, watch: await view.endSendWatch() });
    });
    // Unlink before the close: a read already open sees end of file once its only writer closes,
    // and a later `< ./local-held-*` finds no FIFO rather than waiting for a writer.
    for (const path of heldPaths) await cleanup(() => rm(path, { force: true }));
    for (const gate of gates) await cleanup(() => gate.close());
    await prompt?.catch(() => undefined);
    await cleanup(() => idle(rig.pi));
    await cleanup(() => rpc(rig.pi, { mode: interruptMode, type: "set_interrupt_mode" }));
    if (steeringMode !== "one-at-a-time") {
      await cleanup(() => rpc(rig.pi, { mode: steeringMode, type: "set_steering_mode" }));
    }
    for (const error of errors.slice(1)) {
      const status = error instanceof Error ? error.message : String(error);
      console.error(`${phase} / ${heldOperation}: cleanup failed too: ${status}`);
    }
    if (errors.length > 0) throw errors[0];
  });
  const heldSend = dispatchSend(heldOperation, heldMarker);
  await check([
    // The pinned baseline draws this Send out of journal order.
    { ...heldSend, baseline: "wrong order", heldTurn: held },
    {
      ...words("steer during a held Bash call", heldOperation, "user", heldSecondOutput, (row) =>
        exactUserText(row, held.steer)
      ),
      id: piPersonId,
    },
    ...tools(heldOperation, "pi", heldFirst).map((tool) => ({
      ...tool,
      kind: `first held Bash ${tool.kind}`,
    })),
    ...tools(heldOperation, "pi", heldSecond).map((tool) => ({
      ...tool,
      kind: `second held Bash ${tool.kind}`,
    })),
    {
      ...words("reply to the Send after the held turn", heldOperation, "assistant", heldReply),
      exactPart: heldReply,
      id: piAssistantId,
      select: (rows) => {
        const taken = heldSend.select?.(rows);
        return taken && rows.find((row) => row.line > taken.line && exactPiReply(row, heldReply));
      },
    },
  ]);

  await arm("Oh My Pi compaction");
  await attempt("Pi compact RPC", async () => {
    await idle(rig.pi);
    await rpc(rig.pi, { type: "compact" });
    await piPrompt("Reply CONVERSATION-PI-COMPACT-ACK only.");
  });
  await check([
    event(
      "compaction summary",
      "Pi compact RPC",
      "Oh My Pi compaction summary",
      typeIs("compaction"),
      piSummary
    ),
    {
      ...words(
        "reply after compaction",
        "Pi compact RPC",
        "assistant",
        "CONVERSATION-PI-COMPACT-ACK",
        textFrom("assistant", "CONVERSATION-PI-COMPACT-ACK")
      ),
      id: piAssistantId,
    },
  ]);

  await arm("Oh My Pi branch move");
  const abandoned = view.page
    .getByTestId("agent-thread")
    .getByTestId("agent-message-assistant")
    .getByText("CONVERSATION-PI-OLD-BRANCH", { exact: true });
  await attempt("Pi navigate_tree summarize", async () => {
    const state = await rpc(rig.pi, { type: "get_tree" });
    const target = text(state.leafId);
    if (!target) throw new Error("Pi did not name its current branch leaf");
    await piPrompt("Reply CONVERSATION-PI-OLD-BRANCH only.");
    await abandoned.first().waitFor({ timeout: 15000 });
    await rpc(rig.pi, { entryId: target, summarize: true, type: "navigate_tree" });
    await piPrompt("Reply CONVERSATION-PI-BRANCH-ACK only.");
    if (!baseline) {
      await waitFor(
        "the attached view to remove the abandoned branch",
        async () => ((await abandoned.count()) === 0 ? true : undefined),
        15000,
        signal
      );
    }
  });
  await check([
    event(
      "branch summary",
      "Pi navigate_tree summarize",
      "Oh My Pi branch summary",
      typeIs("branch_summary"),
      piSummary
    ),
    {
      ...words(
        "reply after branch move",
        "Pi navigate_tree summarize",
        "assistant",
        "CONVERSATION-PI-BRANCH-ACK",
        textFrom("assistant", "CONVERSATION-PI-BRANCH-ACK")
      ),
      id: piAssistantId,
    },
  ]);
  if (!baseline && (await abandoned.count()) > 0) {
    reports.push({
      baseline: "missing",
      failures: ["reload replay retained an abandoned branch"],
      kind: "branch replacement",
      operation: "Pi navigate_tree summarize",
      phase,
    });
  }

  await arm("Oh My Pi continuation");
  const continuation = process.env.ANTHROPIC_BASE_URL
    ? "interrupt Pi provider stream after real text"
    : "Pi abort and /retry (no gateway URL for the transport cut)";
  await attempt(continuation, async () => {
    if (process.env.ANTHROPIC_BASE_URL) {
      await piPrompt(
        "CONVERSATION-PI-TRANSPORT-INTERRUPT. Count from 1 to 100 in words, one number per line. Do not use tools."
      );
      await idle(rig.pi);
      const log = await transcript(join(rig.pi.home, "../../logs/model-requests.jsonl"));
      if (!log.some((row) => row.fixture === "interrupted after text delta")) {
        throw new Error("the proxy did not see a real text delta to interrupt");
      }
      return;
    }
    const prompt = rpc(
      rig.pi,
      {
        message:
          "Call bash with command `sleep 12; printf CONVERSATION-PI-INTERRUPTED`, then reply OK.",
        type: "prompt",
      },
      "prompt_result"
    );
    try {
      await seen(
        "the interrupted turn's own tool call",
        (row) => bashCall(row, "pi", "sleep 12; printf CONVERSATION-PI-INTERRUPTED") !== "",
        20000
      );
      await rpc(rig.pi, { type: "abort" });
    } finally {
      await prompt;
    }
    await piPrompt("/retry");
    await idle(rig.pi);
  });
  await check([
    event(
      "continuation reminder",
      continuation,
      "Oh My Pi continued-turn reminder",
      custom("continue-reminder"),
      customBody
    ),
    // The reply the proxy cuts ends on an error. A run of the head's plugins on an older web
    // (c-old-clients step 2) judges the notice of it without a gateway too, where no reply fails
    // and the case fails unseen, since that run must judge every row of a kind the web knows.
    ...(process.env.ANTHROPIC_BASE_URL || (view.olderDispatch && !baseline)
      ? [failedReplyNotice(continuation)]
      : []),
  ]);

  await arm("Oh My Pi native Prewalk and Vibe");
  await piPrompt("/conversation-mode-tools off");
  try {
    await attempt(prewalkOperation, async () => {
      try {
        await piPrompt("/prewalk anthropic/claude-fable-5-1");
        await piPrompt(piModePrompts.prewalk);
      } finally {
        await piPrompt("/prewalk off");
      }
    });
    await attempt(vibeFirstOperation, async () => {
      await piPrompt("/conversation-vibe on");
      await piPrompt(piModePrompts.vibeFirst);
    });
    await attempt(vibeSecondOperation, () => piPrompt(piModePrompts.vibeSecond));
    await attempt(modesOffOperation, async () => {
      await piPrompt("/conversation-vibe off");
      await piPrompt(piModePrompts.disabled);
      await idle(rig.pi);
    });
  } finally {
    await piPrompt("/conversation-mode-tools restore");
  }
  const modeLog = new Journal(join(rig.pi.home, "cwd", piModeLog));
  const modesOffReply = "CONVERSATION-MODES-OFF-ACK";
  await check([
    ...piModeChecks(await modeLog.read(), rig.pi.id),
    {
      ...words("post-mode assistant reply", modesOffOperation, "assistant", modesOffReply),
      exactPart: modesOffReply,
      id: piAssistantId,
      select: (rows) => {
        const reply = answerTo(rows, piModePrompts.disabled, modesOffReply);
        return reply && exactPiReply(reply, modesOffReply) ? reply : undefined;
      },
    },
  ]);

  await arm("Oh My Pi custom senders and typed skill");
  const customOperation = "Pi /conversation-custom-events";
  await attempt(customOperation, async () => {
    await piPrompt("/conversation-custom-events");
    await piPrompt("The custom notices are fixture data. Reply CONVERSATION-PI-CUSTOM-ACK only.");
  });
  const skillOperation = "Pi /skill:conversation-test-fixture";
  const skillName = "conversation-test-fixture";
  const skillArgs = "CONVERSATION-PI-USER-SKILL";
  const skillCommand = `/skill:${skillName} ${skillArgs}`;
  await attempt(skillOperation, async () => {
    const data = await rpc(rig.pi, { type: "get_available_commands" });
    if (
      !blocks(data.commands).some(
        (command) => command.name === `skill:${skillName}` && command.source === "skill"
      )
    ) {
      throw new Error("Pi did not discover the isolated fixture skill");
    }
    await piPrompt(skillCommand);
  });
  const typedOperation = "Pi native typed input";
  const typedInput = "Reply CONVERSATION-PI-TYPED-ACK only. Do not call tools.";
  await attempt(typedOperation, async () => {
    await piPrompt(`/conversation-typed ${typedInput}`);
    await idle(rig.pi);
  });
  await check([
    ...piCustomChecks(customOperation),
    {
      ...words("skill-prompt (person)", skillOperation, "user", skillArgs, (row) => {
        const message = row.type === "custom_message" ? row : fields(row.message);
        const details = fields(message.details);
        return (
          message.customType === "skill-prompt" &&
          message.attribution === "user" &&
          (details.prompt === skillCommand ||
            (details.name === skillName && details.args === skillArgs))
        );
      }),
      baseline: "missing",
      id: (row) => `u:omp:${text(row.id)}`,
      personText: skillCommand,
    },
    {
      ...words("person typed prompt", typedOperation, "user", typedInput, (row) =>
        exactUserText(row, typedInput)
      ),
      id: piPersonId,
      personText: typedInput,
    },
  ]);

  await arm("Oh My Pi Legion-managed inputs");
  const daemonOperation = "Pi managed RPC prompt";
  const daemonInput = "Reply CONVERSATION-PI-DAEMON-ACK only. Do not call tools.";
  const managedSendOperation = "Dispatch Send to managed Pi";
  const managedSendMarker = "CONVERSATION-PI-MANAGED-SEND";
  const controllerOperation = "Pi tagged controller start";
  const controllerInput = "Reply CONVERSATION-PI-CONTROLLER-ACK only. Do not call tools.";
  await attempt(daemonOperation, async () => {
    await piPrompt("/conversation-claim");
    await seen(
      "the Legion-managed session marker from the role claim",
      (row) =>
        row.type === "custom" &&
        row.customType === "legion-managed-session" &&
        fields(row.data).session_id === rig.pi.id
    );
    await piPrompt(daemonInput);
  });
  await attempt(managedSendOperation, () => send(managedSendMarker));
  await attempt(controllerOperation, async () => {
    await piPrompt(`/conversation-controller-start ${controllerInput}`);
    await idle(rig.pi);
  });
  await check([
    promptEvent(
      "daemon task",
      daemonOperation,
      "Legion daemon",
      daemonInput,
      "pi",
      (row) => fields(row.message).tag === undefined
    ),
    dispatchSend(managedSendOperation, managedSendMarker),
    promptEvent(
      "controller start",
      controllerOperation,
      "Legion controller",
      controllerInput,
      "pi",
      (row) => fields(row.message).tag === CONTROLLER_START_TAG
    ),
  ]);
  await earlierTurns("Oh My Pi", cardsOperation, () =>
    padWithCards(rig.pi, journal, (rows) => rows, "CONVERSATION-PI-EARLIER-CARD", signal)
  );

  runtime = await legacySession(rig.pi);
  journal = new Journal(runtime.transcript);
  phase = "Oh My Pi legacy resume";
  caseFloor = 0;
  view.clearCapture();
  await attempt("Pi switch_session with the legacy view open", async () => {
    await view.open(runtime.id, false);
    const responder = view.replies.length;
    await rpc(rig.pi, { sessionPath: runtime.transcript, type: "switch_session" });
    const state = await rpc(rig.pi, { type: "get_state" });
    if (state.sessionId !== runtime.id) throw new Error("Pi resumed a different session");
    await view.waitResponder(responder);
    await piPrompt("Reply CONVERSATION-PI-LEGACY-ACK only.");
  });
  await check(
    [
      event(
        "legacy hookMessage",
        "Pi switch_session with the legacy view open",
        "Oh My Pi plug-in or hook context",
        (row) => row.id === "5eed0001",
        messageBody
      ),
    ],
    "replay"
  );
  await earlierTurns("Oh My Pi legacy resume", cardsOperation, () =>
    padWithCards(runtime, journal, (rows) => rows, "CONVERSATION-PI-LEGACY-CARD", signal)
  );

  runtime = rig.cc;
  journal = new Journal(runtime.transcript);
  runtimeName = "cc";
  phase = "Claude Code opening attachments";
  caseFloor = 0;
  view.clearCapture();
  await idle(rig.cc);
  await view.open(runtime.id);
  await check(
    [
      ...(
        [
          ["tool list", "tool list change", "deferred_tools_delta"],
          ["skill list", "skill list change", "skill_listing"],
          ["model identity", "model identity", "model"],
          ["date", "date context", "date"],
          ["session context", "session context", "session_context"],
          ["agent list", "agent list change", "agent_listing_delta"],
          ["environment", "environment context", "environment"],
          ["MCP instructions", "MCP instructions change", "mcp_instructions_delta"],
          ["remote session change", "remote session change", "remote_session_change"],
        ] as const
      ).map(([kind, source, type]) =>
        claudeAttachment(
          `model-facing attachment (${kind})`,
          "Claude Code startup prompt",
          source,
          type
        )
      ),
      // The bridge seeds a fresh session with `/rename` before its first prompt.
      commandOutput("Claude Code bridge seeded /rename", "/rename"),
    ],
    "replay"
  );

  await arm("Claude Code native inputs");
  const ccBg = "Claude Code native background Bash";
  const ccFg = "Claude Code native foreground Bash";
  const ccFgCommand = "printf CONVERSATION-CLAUDE-TOOL-RESULT";
  const ccFgInput = `Use Bash once with \`${ccFgCommand}\` (do not background it), then reply CONVERSATION-CLAUDE-REPLY. Do not run another tool.`;
  const ccReasoningInput =
    "Work out 17 times 19, then reply CONVERSATION-CLAUDE-REASONING and the number.";
  const ccBgCommand = "sleep 2; printf CONVERSATION-CLAUDE-BACKGROUND";
  await attempt("Claude Code native effort", async () => {
    await promptWhenIdle(rig.cc, "/effort high", signal);
    await promptWhenIdle(rig.cc, ccReasoningInput, signal);
  });
  await attempt(ccFg, () => promptWhenIdle(rig.cc, ccFgInput, signal));
  await attempt(ccBg, async () => {
    await promptWhenIdle(
      rig.cc,
      `Use Bash once with run_in_background true, command \`${ccBgCommand}\`, and description CONVERSATION-CLAUDE-TASK. Reply CONVERSATION-CLAUDE-STARTED and end your turn. When the runtime reports completion, reply CONVERSATION-CLAUDE-TASK-ACK. Do not poll.`,
      signal
    );
    await seen(
      "Claude Code's task notification",
      (row) => row.turnOrigin === "task_notification" && includes(row, "CONVERSATION-CLAUDE-TASK"),
      30000
    );
    await idle(rig.cc);
  });
  await attempt("Dispatch Send to Claude Code", () => send("CONVERSATION-CLAUDE-DISPATCH"));
  await attempt("Envoy direct send to Claude Code", () =>
    deliverEnvoy(rig, rig.cc, "CONVERSATION-CLAUDE-ENVOY", seen, signal)
  );
  const ccQueued = "Envoy delivery during Claude Code Bash";
  const queuedMarker = "CONVERSATION-CLAUDE-QUEUED";
  const busyCommand = "sleep 15; printf CONVERSATION-CLAUDE-BUSY";
  let queued: Check["queue"];
  await attempt(ccQueued, async () => {
    // Settle before starting the competing operations, then let both run under the same
    // cancellation signal. A ctl failure must not leave an unhandled prompt rejection.
    await idle(rig.cc);
    const operation = async () => {
      const call = await seen(
        "the active Claude Code Bash invocation",
        (row) => bashCall(row, "cc", busyCommand) !== "",
        30000
      );
      const callId = bashCall(call, "cc", busyCommand);
      const callRow = text(call.uuid);
      if (!callRow) throw new Error("The active Claude Code Bash invocation has no journal ID");
      // The bridge logs the delivery under the id of the inbox line claude-envoy wrote it in, the
      // plugin's own, so the event's line is the first delivery it logs after the send; any other
      // logged with it would leave the case unable to tell which line is the event's.
      const before = bridgeDeliveries(await readFile(rig.cc.stderr, { encoding: "utf8", signal }));
      const { event_id } = await envoySend(rig, rig.cc, queuedMarker, signal);
      const eventId = text(event_id);
      if (!eventId) throw new Error("The listener did not return a delivery event ID");
      const bridgeLogLine = await waitFor(
        "that Envoy event to queue in the Claude Code bridge",
        async (budget) => {
          // Read the journal after the bridge log, so a completed Bash cannot qualify
          // just because the bridge still has an assistant step open.
          const log = await readFile(rig.cc.stderr, { encoding: "utf8", signal: budget.signal });
          const logged = bridgeDeliveries(log).slice(before.length);
          if ((await journal.read()).some((row) => bashResult(row, "cc", callId)))
            throw new Error("Claude Code Bash ended before its delivery was observed queued");
          const [delivery, other] = logged;
          if (delivery === undefined) return undefined;
          if (other !== undefined)
            throw new Error(
              `The Claude Code bridge logged ${logged.length} deliveries after the Envoy event, not one`
            );
          if (delivery.form === "starts a turn")
            throw new Error("The Claude Code bridge received the Envoy event while idle");
          return delivery.line;
        },
        10000,
        signal
      );
      queued = { bridgeLogLine, callId, callRow, eventId };
    };
    const results = await Promise.allSettled([
      rpc(
        rig.cc,
        {
          message: `Use Bash in the foreground with \`${busyCommand}\`, then reply OK.`,
          type: "prompt",
        },
        "prompt_result"
      ),
      operation(),
    ]);
    for (const result of results) if (result.status === "rejected") throw result.reason;
    await seen("that queued Envoy event in Claude Code's journal", queuedInput);
    await idle(rig.cc);
  });
  function queuedInput(row: TranscriptRow): boolean {
    const eventId = queued?.eventId;
    return eventId !== undefined && textFrom("user", queuedMarker)(row) && holdsCard(row, eventId);
  }
  const ccImage = "CONVERSATION-CLAUDE-IMAGE: reply with OK only.";
  await attempt("Claude Code image input", async () => {
    await idle(rig.cc);
    await claudeInput(
      rig.ccInbox,
      ccImage,
      [
        { text: ccImage, type: "text" },
        { source: { data: fixturePng, media_type: "image/png", type: "base64" }, type: "image" },
      ],
      signal
    );
    await seen(
      "the native Claude Code picture",
      (row) =>
        textFrom("user", ccImage)(row) &&
        blocks(fields(row.message).content).some((part) => part.type === "image")
    );
    await idle(rig.cc);
  });
  const ccPictureSend = "Dispatch picture Send to Claude Code";
  const ccPictureMarker = "CONVERSATION-CLAUDE-PICTURE-SEND";
  await attempt(ccPictureSend, () =>
    send(ccPictureMarker, {
      buffer: Buffer.from(fixturePng, "base64"),
      mimeType: "image/png",
      name: "conversation-picture.png",
    })
  );
  await attempt("Claude Code local /usage", () => promptWhenIdle(rig.cc, "/usage", signal));
  await attempt("Claude Code native plug-in note", () =>
    promptWhenIdle(rig.cc, "CONVERSATION-CLAUDE-NOTE-PROBE. Reply OK only.", signal)
  );
  const ccSkill = "Claude Code native Skill tool";
  await attempt(ccSkill, () =>
    promptWhenIdle(
      rig.cc,
      "Call the Skill tool with skill name live-conversation:fixture-steps. Then follow its instructions exactly.",
      signal
    )
  );
  const notification = event(
    "engine/tool delivery: task notification",
    ccBg,
    "Claude Code task notification",
    (row) =>
      row.promptSource === "system" &&
      row.turnOrigin === "task_notification" &&
      fields(row.origin).kind === "task-notification" &&
      includes(row, "CONVERSATION-CLAUDE-TASK"),
    (row) =>
      nonempty(/^<summary>([\s\S]*?)<\/summary>\r?$/m.exec(text(fields(row.message).content))?.[1]),
    claudeSource
  );
  // The task reminder case keeps the queued operation, whose failure invalidates it and which keys
  // main's drawing of it in main's view's report, though its row need not be the queued turn's: its
  // report records which row its select took, and from where.
  const reminderKind = "model-facing attachment (task reminder)";
  let reminder: TaskReminderTaken | undefined;
  await check([
    {
      ...promptEvent(
        "bridge RPC prompt",
        ccFg,
        "Legion",
        ccFgInput,
        "cc",
        (row) => typeof row.uuid === "string" && row.isMeta !== true
      ),
      // The old person bubble renders Markdown, so its inline code has no delimiters.
      personText: ccFgInput.replaceAll("`", ""),
    },
    unrecordedPicture("Claude Code image input", ccImage),
    pictureSend(ccPictureSend, ccPictureMarker),
    {
      ...words("answer", ccFg, "assistant", "CONVERSATION-CLAUDE-REPLY"),
      select: (rows) => answerTo(rows, ccFgInput, "CONVERSATION-CLAUDE-REPLY"),
    },
    {
      ...words(
        "reasoning",
        "Claude Code native effort",
        "assistant",
        "CONVERSATION-CLAUDE-REASONING"
      ),
      reasoning: true,
      select: (rows) => {
        const answer = answerTo(rows, ccReasoningInput, "CONVERSATION-CLAUDE-REASONING");
        const id = fields(answer?.message).id;
        return id === undefined
          ? undefined
          : rows.find(
              (row) =>
                roleOf(row) === "assistant" &&
                fields(row.message).id === id &&
                blocks(fields(row.message).content).some(
                  (part) => part.type === "thinking" || part.type === "redacted_thinking"
                )
            );
      },
    },
    ...tools(ccFg, "cc", ccFgCommand),
    words(
      "slash command echo",
      "Claude Code local /usage",
      "user",
      "/usage",
      (row) => row.type === "user" && includes(row, "<command-name>/usage</command-name>")
    ),
    commandOutput("Claude Code native effort", "/effort"),
    commandOutput("Claude Code local /usage", "/usage"),
    dispatchSend("Dispatch Send to Claude Code", "CONVERSATION-CLAUDE-DISPATCH"),
    {
      ...words(
        "Envoy delivery",
        "Envoy direct send to Claude Code",
        "user",
        "CONVERSATION-CLAUDE-ENVOY"
      ),
      source: envoySource,
      id: claudeSource,
      eventBody: claudeEnvoyBody,
    },
    {
      ...words(
        "queued input / mid-turn Envoy delivery",
        ccQueued,
        "user",
        queuedMarker,
        queuedInput
      ),
      source: envoySource,
      id: claudeSource,
      eventBody: claudeEnvoyBody,
      queue: queued,
    },
    {
      ...notification,
      baseline: "wrong source",
    },
    {
      ...claudeAttachment(reminderKind, ccQueued, "task reminder", "task_reminder"),
      select: (rows) => {
        const call = queued?.callId;
        const result =
          call === undefined ? undefined : rows.find((row) => bashResult(row, "cc", call));
        reminder = taskReminder(rows, result?.line, rows.find(queuedInput)?.line);
        return reminder?.row;
      },
    },
    words(
      "reply to background completion",
      ccBg,
      "assistant",
      "CONVERSATION-CLAUDE-TASK-ACK",
      textFrom("assistant", "CONVERSATION-CLAUDE-TASK-ACK")
    ),
    {
      ...claudeAttachment(
        "third-party plug-in hook context",
        "Claude Code UserPromptSubmit hook",
        "UserPromptSubmit hook context",
        "hook_additional_context"
      ),
      select: (rows) =>
        rows.find(
          (row) =>
            attachment("hook_additional_context")(row) &&
            render(row.attachment).includes("CONVERSATION-CLAUDE-HOOK-PRIVATE")
        ),
    },
    event(
      "engine or plug-in meta note",
      "Claude Code native plug-in note",
      "Claude Code plugin live-conversation",
      (row) =>
        fields(row.origin).kind === "plugin" && includes(row, "CONVERSATION-CLAUDE-PLUGIN-NOTE"),
      claudeMessageBody,
      claudeSource
    ),
    event(
      "model input from a tool",
      ccSkill,
      "Claude Code tool Skill",
      (row) =>
        row.type === "user" &&
        typeof row.sourceToolUseID === "string" &&
        includes(row, "CONVERSATION-CLAUDE-SKILL-PRIVATE"),
      claudeMessageBody,
      claudeSource
    ),
    words(
      "reply to the Skill tool input",
      ccSkill,
      "assistant",
      "CONVERSATION-CLAUDE-SKILL-ACK",
      textFrom("assistant", "CONVERSATION-CLAUDE-SKILL-ACK")
    ),
    {
      ...claudeAttachment(
        "model-facing attachment (token count)",
        "Claude Code native effort",
        "token count",
        "total_tokens_reminder"
      ),
      select: (rows) => {
        // The tool runtime also sends reminders for other requests in this phase.
        const input = rows.find(textFrom("user", ccReasoningInput));
        return (
          input &&
          rows.find(
            (row) => row.parentUuid === input.uuid && attachment("total_tokens_reminder")(row)
          )
        );
      },
    },
  ]);
  const reminderReport = reports.find(
    (report) => report.phase === phase && report.kind === reminderKind
  );
  if (reminderReport !== undefined && reminder !== undefined) {
    const { row, taken, queuedTurn } = reminder;
    reminderReport.evidence = { taskReminder: { line: row.line, taken, queuedTurn } };
  }

  await arm("Claude Code compaction");
  await attempt("Claude Code local /compact", () => promptWhenIdle(rig.cc, "/compact", signal));
  await attempt("Claude Code prompt after compact", () =>
    promptWhenIdle(rig.cc, "Reply CONVERSATION-CLAUDE-COMPACT-ACK only.", signal)
  );
  await check([
    {
      ...event(
        "compaction",
        "Claude Code local /compact",
        "Claude Code compaction",
        (row) => row.type === "system" && row.subtype === "compact_boundary",
        messageBody,
        claudeSource
      ),
      bodyRow: (boundary, rows) =>
        rows.find(
          (row) =>
            row.line > boundary.line &&
            row.parentUuid === boundary.uuid &&
            row.type === "user" &&
            row.isCompactSummary === true &&
            typeof fields(row.message).content === "string"
        ),
    },
    commandOutput("Claude Code local /compact", "/compact"),
    claudeAttachment(
      "model-facing attachment (invoked skills)",
      "Claude Code local /compact",
      "invoked skills",
      "invoked_skills"
    ),
    words(
      "reply after compaction",
      "Claude Code prompt after compact",
      "assistant",
      "CONVERSATION-CLAUDE-COMPACT-ACK",
      textFrom("assistant", "CONVERSATION-CLAUDE-COMPACT-ACK")
    ),
  ]);

  await arm("Claude Code followed Dispatch issue");
  const ccFollowed = "Dispatch message.created on Claude Code's followed issue";
  const issueMessage = "Reply CONVERSATION-CLAUDE-FOLLOWED-ACK only.\n  The blue kite stays here.";
  let storedIssueMessageId = "";
  const followedCard = (row: TranscriptRow): boolean => {
    if (!storedIssueMessageId || !text(row.uuid) || row.type !== "user" || roleOf(row) !== "user") {
      return false;
    }
    // The pane bridge can store the card across two native text blocks. Join them as the bridge
    // does for its delivery ACK, then match the stored Dispatch message, not a quoted body.
    const card = messageBody(row).join("\n");
    if (!card.startsWith("envoy:\n")) return false;
    let decoded: unknown;
    try {
      decoded = decode(card);
    } catch {
      return false;
    }
    const envoy = fields(fields(decoded).envoy);
    const dispatch = fields(envoy.dispatch);
    const actor = fields(dispatch.actor);
    const payload = fields(dispatch.payload);
    return (
      envoy.from === "dispatch" &&
      /^dispatch-\d+$/.test(text(envoy.id)) &&
      dispatch.type === "message.created" &&
      dispatch.owner === rig.issue &&
      actor.kind === "user" &&
      actor.id === rig.person &&
      payload.id === storedIssueMessageId &&
      payload.body === issueMessage
    );
  };
  await attempt(ccFollowed, async () => {
    // The conversation fixtures skip the rig's setup_prompt. Use the same native tool and
    // verify that the listener recorded the follow before the person posts.
    const topic = legacyDispatchIssueSubject(rig.issue, ">");
    await promptWhenIdle(
      rig.cc,
      `Call mcp__legion__envoy_subscribe with ${JSON.stringify({ topics: [topic] })}. Then reply OK.`,
      signal
    );
    await waitFor(
      "the listener to record Claude Code's issue follow",
      async ({ signal }) => {
        const interests = await fetch(
          new URL(`/v1/interests/${encodeURIComponent(rig.cc.id)}`, rig.listener),
          { redirect: "error", signal }
        );
        if (interests.status === 404 || interests.status === 503) {
          await interests.body?.cancel();
          return undefined;
        }
        if (!interests.ok) {
          throw new Error(
            `Could not read Claude Code's listener interests: HTTP ${interests.status}`
          );
        }
        const { topics } = fields(await interests.json());
        return Array.isArray(topics) && topics.includes(topic) ? true : undefined;
      },
      20000,
      signal
    );
    const stored = await post(
      rig.url,
      `/api/v1/issues/${encodeURIComponent(rig.issue)}/messages`,
      { body: issueMessage },
      signal,
      { "X-Dispatch-User": rig.person }
    );
    const id = text(stored.id);
    const author = fields(stored.author);
    if (
      !id ||
      stored.issue_key !== rig.issue ||
      stored.target !== null ||
      stored.body !== issueMessage ||
      author.kind !== "user" ||
      author.id !== rig.person
    ) {
      throw new Error("Dispatch did not store the fixture person's exact untargeted issue message");
    }
    storedIssueMessageId = id;
    await seen("the stored Dispatch issue message in Claude Code's journal", followedCard);
    await idle(rig.cc);
  });
  await check([
    {
      ...event(
        "followed Dispatch event card",
        ccFollowed,
        "Envoy message from dispatch",
        followedCard,
        claudeMessageBody,
        claudeSource
      ),
      baseline: "wrong source",
      baselinePersonId: oldClaudePersonId,
      select: (rows) => {
        const [row, duplicate] = rows.filter(followedCard);
        return duplicate === undefined ? row : undefined;
      },
    },
  ]);
  await earlierTurns(
    "Claude Code",
    `Claude Code pane ${AGENT_STREAM_LIMITS.historyMessages + 1} /effort commands`,
    () => padWithEfforts(rig.cc, journal, (rows) => only("cc", rows, rig.cc.id), signal)
  );
  return reports;
}

/** The texts of the row Claude Code writes for a person's interrupt, measured in the 2.1.310
 *  bundle. */
const claudeInterrupts = [
  "[Request interrupted by user for tool use]",
  "[Request interrupted by user]",
];

/** A user row of Claude Code's own that holds one of its interrupt texts and nothing else. */
function claudeInterrupt(row: TranscriptRow): boolean {
  return (
    row.type === "user" &&
    roleOf(row) === "user" &&
    row.isMeta !== true &&
    blocks(fields(row.message).content).every((part) => part.type === "text") &&
    claudeInterrupts.includes(messageBody(row).join("\n"))
  );
}

/**
 * The live view's own Stop, pressed while a Claude Code turn runs a foreground Bash call, and the
 * interrupt row Claude Code writes for it: under Claude Code with its words, after the stopped call
 * and before the next reply, live and after a reload.
 */
export async function claudeStopScenario(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean,
  historyOffered: boolean
): Promise<Report[]> {
  const { signal } = view;
  const runtime = rig.cc;
  const journal = new Journal(runtime.transcript);
  const phase = "Claude Code live view Stop";
  const operation = "Live view Stop of a Claude Code turn";
  const started = "local-claude-stop-started";
  const command = `printf started > ./${started}; sleep 60; printf CONVERSATION-CLAUDE-NOT-STOPPED`;
  const reply = "CONVERSATION-CLAUDE-AFTER-STOP-ACK";
  const after = `Reply ${reply} only. Do not call tools.`;
  await waitIdle(runtime, signal);
  await view.open(runtime.id);
  view.clearCapture();
  const floor = (await journal.read()).length;
  const scope = (rows: TranscriptRow[]) =>
    only("cc", rows, runtime.id).filter((row) => row.line > floor);
  const failures = new Map<string, string>();
  try {
    // Both run under the view's signal, so a Stop that fails leaves no prompt rejection unhandled.
    const results = await Promise.allSettled([
      sendRpc(
        runtime,
        {
          message: `Use Bash once in the foreground (run_in_background false) with \`${command}\`. Wait for it to finish, then reply CONVERSATION-CLAUDE-NOT-STOPPED. Do not run another tool.`,
          type: "prompt",
        },
        "prompt_result",
        signal
      ),
      (async () => {
        const marker = Bun.file(join(runtime.home, "cwd", started));
        await waitFor(
          "the foreground Bash call to start",
          async () => ((await marker.exists()) ? true : undefined),
          60000,
          signal
        );
        await view.stop();
        await waitFor(
          "Claude Code's interrupt row",
          async () => scope(await journal.read()).find(claudeInterrupt),
          15000,
          signal
        );
      })(),
    ]);
    for (const result of results) if (result.status === "rejected") throw result.reason;
    await promptWhenIdle(runtime, after, signal);
    await waitIdle(runtime, signal);
  } catch (error) {
    recordFailure(failures, phase, operation, error, signal);
  }
  const cases: Check[] = [
    ...tools(operation, "cc", command).filter(({ kind }) => kind === "tool call"),
    {
      ...event(
        "interrupt row",
        operation,
        "Claude Code",
        claudeInterrupt,
        claudeMessageBody,
        claudeSource
      ),
      // `main` draws the row as the person's own message, with Claude Code's words.
      baseline: "wrong source",
      baselinePersonId: oldClaudePersonId,
    },
    {
      ...words("reply after the stop", operation, "assistant", reply),
      select: (rows) => answerTo(rows, after, reply),
    },
  ];
  const reports = await checkPhase({ baseline, journal, mode: "frame", phase, scope, view, cases });
  for (const report of reports) {
    const failed = failures.get(report.operation);
    if (failed === undefined) continue;
    report.failures.push(`native operation: ${failed}`);
    delete report.verdict;
  }
  const ceiling = (await journal.read()).length;
  reports.push(
    ...(await paneEarlierTurns({
      view,
      runtime,
      journal,
      phase,
      phases: [
        {
          cases,
          failed: failures,
          scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
        },
      ],
      baseline,
      historyOffered,
    }))
  );
  return reports;
}

/**
 * Claude Code's command-output rows of what Dispatch sends: a person's Send whose whole text is a
 * command-output block, the person's own row with its Dispatch tag, and the `/model` the live
 * view's model picker sends, whose output Claude Code writes as its own row. Both are checked live
 * and after a reload. The pick comes last, so no turn runs on the model it picked.
 */
export async function claudeCommandScenario(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean,
  historyOffered: boolean
): Promise<Report[]> {
  const { signal } = view;
  const runtime = rig.cc;
  const journal = new Journal(runtime.transcript);
  const phase = "Claude Code commands from Dispatch";
  const sendOperation = "Dispatch Send of a command-output block";
  const shapedBody =
    "<local-command-stdout>CONVERSATION-CLAUDE-SHAPED-SEND. Reply OK only and call no tools.</local-command-stdout>";
  let pickOperation = "Dispatch /model from the live view's model picker";
  await waitIdle(runtime, signal);
  await view.open(runtime.id);
  view.clearCapture();
  const floor = (await journal.read()).length;
  const scope = (rows: TranscriptRow[]) =>
    only("cc", rows, runtime.id).filter((row) => row.line > floor);
  const seen = scopedSeen(journal, scope, signal);
  const failures = new Map<string, string>();
  let shaped: StoredSend | undefined;
  try {
    shaped = await view.send(shapedBody);
    try {
      await seen("Claude Code's row of the Send", (row) => exactUserText(row, shapedBody));
    } finally {
      // This Send checks no reader's place, so its watch is only ended.
      await view.endSendWatch();
    }
    await waitIdle(runtime, signal);
  } catch (error) {
    recordFailure(failures, phase, sendOperation, error, signal);
  }
  const modelOutput = commandOutput(pickOperation, "/model");
  try {
    if (!(await view.pickModel())) {
      // The page offers no other model: send what its picker sends (`switchMessageInput`).
      pickOperation = "Dispatch /model as the live view's model picker sends it";
      await post(
        rig.url,
        `/api/v1/agents/${encodeURIComponent(runtime.id)}/messages`,
        { body: "/model anthropic/haiku", connected_only: true, delivery: "steer" },
        signal,
        { "X-Dispatch-User": rig.person }
      );
    }
    await waitFor(
      "Claude Code's /model output row",
      async () => modelOutput.select?.(scope(await journal.read())),
      60000,
      signal
    );
    await waitIdle(runtime, signal);
  } catch (error) {
    recordFailure(failures, phase, pickOperation, error, signal);
  }
  const cases: Check[] = [
    {
      // `main` drops the row, a command-output shape on the `command` door, so the session draws
      // nothing of the Send; its page still draws Dispatch's own copy, which this does not count.
      baseline: "missing",
      ...(shaped === undefined ? {} : { dispatch: shaped }),
      kind: "Send in a command-output shape",
      operation: sendOperation,
      role: "user",
      select: (rows) => rows.find((row) => exactUserText(row, shapedBody)),
      testId: user,
    },
    { ...modelOutput, operation: pickOperation },
  ];
  const reports = await checkPhase({ baseline, journal, mode: "frame", phase, scope, view, cases });
  for (const report of reports) {
    const failed = failures.get(report.operation);
    if (failed === undefined) continue;
    report.failures.push(`native operation: ${failed}`);
    delete report.verdict;
  }
  // The padding's `/effort` commands are local commands, so no turn runs on the model picked.
  const ceiling = (await journal.read()).length;
  reports.push(
    ...(await paneEarlierTurns({
      view,
      runtime,
      journal,
      phase,
      phases: [
        {
          cases,
          failed: failures,
          scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
        },
      ],
      baseline,
      historyOffered,
    }))
  );
  return reports;
}

/** The most presses of "Load earlier turns" one observation of an earlier-turns phase takes. */
export const earlierPresses = 8;

/**
 * The Claude Code pane's `phases`, those of `phase`, judged once their rows are older than the
 * pane's replay (`earlierTurnsPhase`), behind one `/effort` command more than the replay keeps
 * messages (`padWithEfforts`).
 */
export function paneEarlierTurns({
  view,
  runtime,
  journal,
  phase,
  phases,
  baseline,
  historyOffered = true,
}: {
  view: ConversationPage;
  runtime: Runtime;
  journal: Journal;
  phase: string;
  phases: readonly JudgedPhase[];
  baseline: boolean;
  historyOffered?: boolean;
}): Promise<Report[]> {
  const scope = (rows: TranscriptRow[]) => only("cc", rows, runtime.id);
  return earlierTurnsPhase({
    view,
    id: runtime.id,
    journal,
    scope,
    phase: `${phase}, Load earlier turns`,
    phases,
    padOperation: paneEffortsOperation,
    pad: () => padWithEfforts(runtime, journal, scope, view.signal),
    baseline,
    historyOffered,
  });
}

/**
 * A Claude Code terminal's `phases`, those of `phase` on `terminal`, whose rows `scope` keeps,
 * judged once their rows are older than its replay (`earlierTurnsPhase`), behind `!` commands
 * (`padWithBashCommands`), of which an assistant row written meanwhile is a model call.
 */
export function terminalEarlierTurns({
  view,
  terminal,
  scope,
  phase,
  phases,
  baseline,
  globalPrivateValues,
}: {
  view: ConversationPage;
  terminal: { id: string; journal: Journal; submit(prompt: string): Promise<void> };
  scope: (rows: TranscriptRow[]) => TranscriptRow[];
  phase: string;
  phases: readonly JudgedPhase[];
  baseline: boolean;
  globalPrivateValues?: readonly string[];
}): Promise<Report[]> {
  const replies = async () =>
    scope(await terminal.journal.read()).filter((row) => roleOf(row) === "assistant").length;
  return earlierTurnsPhase({
    view,
    id: terminal.id,
    journal: terminal.journal,
    scope,
    phase: `${phase}, Load earlier turns`,
    phases,
    padOperation: terminalPadOperation,
    pad: () =>
      padWithBashCommands(terminal, scope, "CONVERSATION-CLAUDE-EARLIER-PAD", replies, view.signal),
    baseline,
    globalPrivateValues,
  });
}

/**
 * Event rows older than the replay window, which the live view draws only once the person presses
 * its "Load earlier turns". After its targets each phase writes more rows the view draws than the
 * replay keeps messages, none of them a model turn, so the session's ring keeps none of the
 * targets and the page that draws each reads the session's transcript: an Oh My Pi session's
 * Python execution and custom events sit behind visible Envoy cards, a Claude Code pane's hook
 * context and Envoy card behind local `/effort` commands, and a Claude Code terminal's `!` output
 * behind more `!` commands. Each session is opened only after its rows, so each row must be
 * absent from the opening replay, then drawn from a history page under its sender with its words,
 * once, above every row the replay drew and in journal order, and again after a reload.
 */
export async function historyPageScenario(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean,
  terminal: Omit<Parameters<typeof startNativeTerminal>[0], "fixture" | "modelUrl" | "signal">
): Promise<Report[]> {
  const { signal } = view;
  const failures = new Map<string, string>();
  const attempt = async (phase: string, operation: string, action: () => Promise<unknown>) => {
    signal.throwIfAborted();
    try {
      await action();
    } catch (error) {
      recordFailure(failures, phase, operation, error, signal);
    }
  };
  // An operation that failed leaves its own rows unproved, and a failed padding every row.
  const judged = (phaseReports: Report[], padding: string, written: Report["padding"]) => {
    for (const report of phaseReports) {
      if (report.kind === "earlier turns") report.padding = written;
      const failed = failures.get(report.operation) ?? failures.get(padding);
      if (failed === undefined) continue;
      report.failures.push(`native operation: ${failed}`);
      delete report.verdict;
    }
    return phaseReports;
  };

  const piPhase = "Oh My Pi earlier turns";
  const pi = rig.pi;
  const piJournal = new Journal(pi.transcript);
  await waitIdle(pi, signal);
  const piFloor = (await piJournal.read()).length;
  const piScope = (rows: TranscriptRow[]) => rows.filter((row) => row.line > piFloor);
  const pythonOperation = "Pi /conversation-python";
  const customOperation = "Pi /conversation-custom-events";
  const piReply = "CONVERSATION-PI-HISTORY-ACK";
  const customInput = `The custom notices are fixture data. Reply ${piReply} only.`;
  await attempt(piPhase, pythonOperation, () => promptWhenIdle(pi, "/conversation-python", signal));
  await attempt(piPhase, customOperation, async () => {
    await promptWhenIdle(pi, "/conversation-custom-events", signal);
    await promptWhenIdle(pi, customInput, signal);
    await waitIdle(pi, signal);
  });
  const cardOperation = `Pi ${AGENT_STREAM_LIMITS.historyMessages + 1} visible Envoy cards with no turn`;
  let piPadding: Report["padding"];
  await attempt(piPhase, cardOperation, async () => {
    piPadding = await padWithCards(pi, piJournal, piScope, "CONVERSATION-PI-HISTORY-CARD", signal);
    if (piPadding.modelCalls > 0) throw new Error("A padding card started a turn");
  });
  await view.open(pi.id);
  const reports = judged(
    await checkPhase({
      baseline,
      journal: piJournal,
      mode: "replay",
      pages: earlierPresses,
      phase: piPhase,
      scope: piScope,
      view,
      cases: [
        event(
          "Python execution",
          pythonOperation,
          "Oh My Pi Python execution",
          roleIs("pythonExecution"),
          executionBody
        ),
        ...piCustomChecks(customOperation),
        {
          ...words("reply after the custom events", customOperation, "assistant", piReply),
          id: piAssistantId,
          select: (rows) => answerTo(rows, customInput, piReply),
        },
      ],
    }),
    cardOperation,
    piPadding
  );

  const panePhase = "Claude Code pane earlier turns";
  const pane = rig.cc;
  const paneJournal = new Journal(pane.transcript);
  await waitIdle(pane, signal);
  const paneFloor = (await paneJournal.read()).length;
  const paneScope = (rows: TranscriptRow[]) =>
    only("cc", rows, pane.id).filter((row) => row.line > paneFloor);
  const paneSeen = scopedSeen(paneJournal, paneScope, signal);
  const promptOperation = "Claude Code pane prompt";
  const paneReply = "CONVERSATION-CLAUDE-HISTORY-ACK";
  const paneInput = `CONVERSATION-CLAUDE-HISTORY-PROMPT. Reply ${paneReply} only.`;
  await attempt(panePhase, promptOperation, async () => {
    await promptWhenIdle(pane, paneInput, signal);
    await waitIdle(pane, signal);
  });
  const paneCardOperation = "Envoy card to the Claude Code pane";
  const paneCardMarker = "CONVERSATION-CLAUDE-HISTORY-CARD";
  let paneCardEvent = "";
  await attempt(panePhase, paneCardOperation, async () => {
    paneCardEvent = await deliverEnvoy(rig, pane, paneCardMarker, paneSeen, signal);
    if (!paneCardEvent) throw new Error("The listener did not return a delivery event ID");
  });
  // The head's pane inbox writes a card to an idle pane as a prompt of two text blocks, the card's
  // text split at its last line (`paneCardText` in packages/claude-envoy/src/legion-inbox.ts);
  // `main`'s writes it as one. Either way the row holds the card's own `id:` line.
  const paneCard = (row: TranscriptRow) =>
    paneCardEvent !== "" &&
    textFrom("user", paneCardMarker)(row) &&
    blocks(fields(row.message).content).every((part) => part.type === "text") &&
    holdsCard(row, paneCardEvent);
  let panePadding: Report["padding"];
  await attempt(panePhase, paneEffortsOperation, async () => {
    panePadding = await padWithEfforts(pane, paneJournal, paneScope, signal);
    if (panePadding.modelCalls > 0) throw new Error("A padding command asked the model");
  });
  await view.open(pane.id);
  reports.push(
    ...judged(
      await checkPhase({
        baseline,
        journal: paneJournal,
        mode: "replay",
        pages: earlierPresses,
        phase: panePhase,
        scope: paneScope,
        view,
        cases: [
          {
            ...claudeAttachment(
              "plug-in hook context",
              promptOperation,
              "UserPromptSubmit hook context",
              "hook_additional_context"
            ),
            select: (rows) =>
              rows.find(
                (row) =>
                  attachment("hook_additional_context")(row) &&
                  render(row.attachment).includes("CONVERSATION-CLAUDE-HOOK-PRIVATE")
              ),
          },
          {
            ...words("reply to the pane prompt", promptOperation, "assistant", paneReply),
            select: (rows) => answerTo(rows, paneInput, paneReply),
          },
          {
            // `main` has no pane card: it draws the row as the person's own message, live and in
            // a page, and a baseline case with a sender expects the person's row with its words.
            ...words("pane Envoy card", paneCardOperation, "user", paneCardMarker, paneCard),
            source: envoySource,
            id: claudeSource,
            eventBody: claudeEnvoyBody,
          },
        ],
      }),
      paneEffortsOperation,
      panePadding
    )
  );

  const terminalPhase = "Claude Code terminal earlier turns";
  const startOperation = "start the Claude Code terminal";
  const model = startStandInModel("CONVERSATION-CLAUDE-TERMINAL-ACK");
  try {
    const session = await startNativeTerminal({
      ...terminal,
      fixture: "history",
      modelUrl: model.url,
      signal,
    }).catch((error: unknown) => {
      const status = recordFailure(failures, terminalPhase, startOperation, error, signal);
      reports.push({
        baseline: "shown",
        failures: [`native operation: ${status}`],
        kind: "earlier turns",
        operation: startOperation,
        phase: terminalPhase,
      });
      return undefined;
    });
    if (session === undefined) return reports;
    try {
      const scope = (rows: TranscriptRow[]) =>
        rows.filter((row) => row.sessionId === session.id && row.isSidechain !== true);
      const seen = scopedSeen(session.journal, scope, signal);
      const printed = (row: TranscriptRow, words: string) =>
        row.type === "user" && messageBody(row).join("\n").startsWith(`<bash-stdout>${words}`);
      const bashOperation = "Claude Code terminal ! command";
      const bashWords = "CONVERSATION-CLAUDE-HISTORY-BASH";
      // The command line spells the words another way, so only the output row holds them.
      const bashOutput = (row: TranscriptRow) => printed(row, `${bashWords}</bash-stdout>`);
      await attempt(terminalPhase, bashOperation, async () => {
        await session.submit("!printf 'CONVERSATION-CLAUDE-HISTORY-%s' BASH");
        await seen("the ! command's output row", bashOutput);
      });
      let terminalPadding: Report["padding"];
      await attempt(terminalPhase, terminalPadOperation, async () => {
        terminalPadding = await padWithBashCommands(
          session,
          scope,
          "CONVERSATION-CLAUDE-HISTORY-PAD",
          async () => model.requests(),
          signal
        );
        if (terminalPadding.modelCalls > 0) throw new Error("A padding command asked the model");
      });
      await view.open(session.id);
      reports.push(
        ...judged(
          await checkPhase({
            baseline,
            journal: session.journal,
            mode: "replay",
            pages: earlierPresses,
            phase: terminalPhase,
            scope,
            view,
            cases: [
              {
                ...event(
                  "! command output",
                  bashOperation,
                  "Claude Code bash output",
                  bashOutput,
                  baseline ? claudeMessageBody : () => [bashWords],
                  claudeSource
                ),
                // `main` draws the output as the person's own message, in Claude Code's tags, and
                // its history page names that message by the person's `u:` and the row's UUID.
                baseline: "wrong source",
                baselinePersonId: (row) => `u:${text(row.uuid)}`,
              },
            ],
          }),
          terminalPadOperation,
          terminalPadding
        )
      );
    } finally {
      await session.stop();
    }
  } finally {
    model.stop();
  }
  return reports;
}
