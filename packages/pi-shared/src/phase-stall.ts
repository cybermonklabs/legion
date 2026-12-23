import { lastCustomEntry } from "./custom-entry";
import { LOCAL_ENVOY_NOTICE } from "./envoy-notice";

export type PhaseStall = "active" | "waiting" | "awaiting-update";

export interface PhaseStallState {
  readonly state: PhaseStall;
  readonly count: number;
}

export type PhaseStallInput =
  | { readonly kind: "inbound" }
  | { readonly kind: "update-answered" }
  | { readonly kind: "tool-call" }
  | {
      readonly kind: "settle";
      readonly lastAssistantText: string;
      readonly backgroundWork?: boolean | undefined;
    }
  | { readonly kind: "refused"; readonly message: string }
  | { readonly kind: "reminded" };

export type TurnEnd = Extract<PhaseStallInput, { kind: "settle" | "refused" }>;

export interface PhaseStallStep {
  readonly state: PhaseStallState;
  readonly remind?: true;
}

export const PHASE_STALL_ENTRY = "legion-phase-stall";

const TOOL_CALL_SHAPED = /<(?:[\w-]+:)?(?:function_calls\b|invoke\s+name\s*=|parameter\s+name\s*=)/;

export function owedReminder(work: string): string {
  return (
    `Your turn ended with ${work} still owed. Legion's record holds it open for your role.\n\n` +
    "Call `legion` with op `handoff_complete` now if the work is done. " +
    "Use the fields in your role's instructions.\n\n" +
    "For a production check waiting for deployment or evidence, follow the task's `handoff_complete` instructions for verdict `pending`. " +
    "Set `wake_at` for the next look. Omit `wake_at` on the last look. " +
    "A `pending` report on the last look closes the check as not run.\n\n" +
    "Call `legion` once with op `declare_wait` if you need to wait during an open phase. " +
    "Set `waiting_on` to what you need and `wake_at` to when to check again. " +
    "The wait ends at `wake_at` or when new work arrives. The completion reminder pauses during the wait.\n\n" +
    "On `HANDOFF_NOT_CURRENT_PHASE` or `HANDOFF_NOT_CURRENT_STEP`, stop work on the phase or step you tried to complete. " +
    "Legion sends any next task.\n\n" +
    "On `CHECK_NOT_OPEN`, drop the report unless the refusal says another production check is open. " +
    "Use your newest task for that other check. Its `check_opened_at` must differ from the one you sent. " +
    "Match the look number in the refusal too. " +
    "Report on that check with `check_opened_at` and `look_id` from its task. " +
    "Drop the report if you cannot identify a matching task. Legion sends any next task.\n\n" +
    "On `CHECK_LOOK_NOT_OPEN`, use your newest task with the same `check_opened_at` you sent and the look number in the refusal. " +
    "Retry `handoff_complete` only if that task gives a different `look_id` from the one you sent. " +
    "Use both fields from that task. Otherwise drop the report. Legion sends any next task.\n\n" +
    "On `HANDOFF_ALREADY_RECORDED`, your retry recorded no new completion. " +
    "If this reminder still asks for the same step, read the record with `legion` op `read_record`. " +
    "Check the original `handoff_complete` response for a refusal. Tell your architect if the step is still open.\n\n" +
    "This reminder repeats at the end of every turn when Legion confirms you still owe work. " +
    "Later reminders may arrive after a delay."
  );
}

const TEXT_TOOL_CALL =
  "If you meant to run the tool call written as text in your last message, make it a real tool call. Text alone runs nothing. ";

export function reminderText(lastAssistantText: string, work: string): string {
  const reminder = owedReminder(work);
  return TOOL_CALL_SHAPED.test(lastAssistantText) ? TEXT_TOOL_CALL + reminder : reminder;
}

export function quietReminderText(lastAssistantText: string): string | undefined {
  return TOOL_CALL_SHAPED.test(lastAssistantText) ? TEXT_TOOL_CALL.trimEnd() : undefined;
}

export function recordedTaskText(task: string): string {
  return `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${task}`;
}

export function stepPhaseStall(state: PhaseStallState, input: PhaseStallInput): PhaseStallStep {
  switch (input.kind) {
    case "inbound":
      return { state: { state: "active", count: 0 } };
    case "update-answered":
      return { state: { state: "awaiting-update", count: 0 } };
    case "tool-call":
      return { state: { state: state.state, count: 0 } };
    case "refused":
      return { state };
    case "reminded":
      return { state: { state: "active", count: state.count + 1 } };
    case "settle": {
      if (state.state !== "active") return { state };
      if (input.backgroundWork === true) {
        return { state: { state: "waiting", count: state.count } };
      }
      return { state, remind: true };
    }
  }
}

export function isInbound(message: unknown): boolean {
  if (typeof message !== "object" || message === null || !("role" in message)) return false;
  if (message.role === "user") return true;
  return (
    message.role === "custom" &&
    "customType" in message &&
    message.customType === "envoy-message" &&
    !(
      "details" in message &&
      typeof message.details === "object" &&
      message.details !== null &&
      "localNotice" in message.details &&
      message.details.localNotice === LOCAL_ENVOY_NOTICE.localNotice
    )
  );
}

export function assistantText(message: unknown): string {
  if (typeof message !== "object" || message === null) return "";
  if (!("role" in message) || message.role !== "assistant" || !("content" in message)) return "";
  if (!Array.isArray(message.content)) return "";
  return message.content
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      block.type === "text" &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("\n");
}

export function assistantRanTool(message: unknown): boolean {
  if (typeof message !== "object" || message === null) return false;
  if (!("role" in message) || message.role !== "assistant" || !("content" in message)) return false;
  if (!Array.isArray(message.content)) return false;
  return message.content.some(
    (block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      (block.type === "toolCall" || block.type === "tool_use")
  );
}

export function assistantRefusal(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (!("stopReason" in message) || message.stopReason !== "error") return undefined;
  const worded =
    "errorMessage" in message && typeof message.errorMessage === "string"
      ? message.errorMessage
      : "";
  return worded === "" ? "error" : worded;
}

export function turnEndOf(message: unknown): TurnEnd {
  const refusal = assistantRefusal(message);
  return refusal === undefined
    ? { kind: "settle", lastAssistantText: assistantText(message) }
    : { kind: "refused", message: refusal };
}

export type RecordedPhaseStall = Exclude<PhaseStall, "awaiting-update">;

export function recordedPhaseStall(state: PhaseStall): RecordedPhaseStall {
  return state === "awaiting-update" ? "waiting" : state;
}

function phaseStallFrom(
  data: object
): { readonly state: RecordedPhaseStall; readonly count: number } | undefined {
  if (!("state" in data) || typeof data.state !== "string") return undefined;
  const recorded = "count" in data ? data.count : undefined;
  const count =
    typeof recorded === "number" && Number.isInteger(recorded) && recorded >= 0 ? recorded : 0;
  switch (data.state) {
    case "active":
    case "waiting":
      return { state: data.state, count };
    case "open":
    case "closed":
      return { state: "active", count };
    case "quiet":
    case "text-call":
      return { state: "active", count: 0 };
    default:
      return undefined;
  }
}

function lastPhaseStallData(branch: readonly unknown[]): object | undefined {
  return lastCustomEntry(branch, PHASE_STALL_ENTRY, (data) =>
    phaseStallFrom(data) === undefined ? undefined : data
  );
}

export const LAST_MESSAGE_LIMIT = 500;

export interface WaitNewsReport {
  readonly waitId: string;
  readonly deliveryKey?: string;
}

export interface PhaseStallEntry {
  readonly state: RecordedPhaseStall;
  readonly count: number;
  readonly reported: boolean;
  readonly reportKey?: string;
  readonly lastMessage?: string;
  readonly waitId?: string;
  readonly unsentNews?: readonly WaitNewsReport[];
}

function phaseStallReportFrom(data: object): {
  readonly reported: boolean;
  readonly reportKey: string | undefined;
} {
  const reported = "reported" in data && data.reported === true;
  const key =
    "reportKey" in data && typeof data.reportKey === "string" ? data.reportKey : undefined;
  return { reported, reportKey: key };
}

export function phaseStallEntryFrom(data: object | undefined): PhaseStallEntry | undefined {
  if (data === undefined) return undefined;
  const stall = phaseStallFrom(data);
  if (stall === undefined) return undefined;
  const report = phaseStallReportFrom(data);
  const lastMessage =
    "lastMessage" in data && typeof data.lastMessage === "string"
      ? data.lastMessage.slice(0, LAST_MESSAGE_LIMIT)
      : "";
  const waitId =
    "waitId" in data && typeof data.waitId === "string" && data.waitId !== ""
      ? data.waitId
      : undefined;
  const unsentNews: WaitNewsReport[] = [];
  if ("unsentNews" in data && Array.isArray(data.unsentNews)) {
    for (const report of data.unsentNews) {
      if (
        typeof report !== "object" ||
        report === null ||
        !("waitId" in report) ||
        typeof report.waitId !== "string" ||
        report.waitId === ""
      )
        continue;
      const deliveryKey =
        "deliveryKey" in report && typeof report.deliveryKey === "string"
          ? report.deliveryKey
          : undefined;
      unsentNews.push({
        waitId: report.waitId,
        ...(deliveryKey === undefined ? {} : { deliveryKey }),
      });
    }
  }
  return {
    state: stall.state,
    count: stall.count,
    reported: report.reported,
    ...(report.reportKey === undefined ? {} : { reportKey: report.reportKey }),
    ...(lastMessage === "" ? {} : { lastMessage }),
    ...(waitId === undefined ? {} : { waitId }),
    ...(unsentNews.length === 0 ? {} : { unsentNews }),
  };
}

export function restorePhaseStallEntry(branch: readonly unknown[]): PhaseStallEntry | undefined {
  return phaseStallEntryFrom(lastPhaseStallData(branch));
}
