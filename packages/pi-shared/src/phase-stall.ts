import { type LegionWaitEvent, LegionWaitSignalDelivery } from "@legion/contracts/legion-api";
import { lastCustomEntry } from "./custom-entry";
import { LOCAL_ENVOY_NOTICE } from "./envoy-notice";

function waitRunNumber(value: unknown): number | undefined {
  if (typeof value !== "number" && (typeof value !== "string" || !/^[1-9][0-9]*$/.test(value))) {
    return undefined;
  }
  const valueAsNumber = Number(value);
  return Number.isSafeInteger(valueAsNumber) && valueAsNumber > 0 ? valueAsNumber : undefined;
}

export function waitEventFrom(envelope: unknown): LegionWaitEvent | undefined {
  if (
    typeof envelope !== "object" ||
    envelope === null ||
    !("topic" in envelope) ||
    typeof envelope.topic !== "string" ||
    !("issued_at" in envelope)
  )
    return undefined;
  const signal = { topic: envelope.topic, issuedAt: envelope.issued_at };
  let event: unknown;
  if (signal.topic.startsWith("notifications.github.") && "payload" in envelope) {
    try {
      event =
        typeof envelope.payload === "string" ? JSON.parse(envelope.payload) : envelope.payload;
    } catch {
      return undefined;
    }
  }
  if (typeof event === "object" && event !== null) {
    const run = "workflow_run" in event ? event.workflow_run : event;
    if (typeof run === "object" && run !== null) {
      Object.assign(signal, {
        run_id: waitRunNumber("run_id" in run ? run.run_id : "id" in run ? run.id : undefined),
        run_attempt: waitRunNumber("run_attempt" in run ? run.run_attempt : undefined),
      });
    }
    if ("sha" in event) Object.assign(signal, { sha: event.sha });
  }
  const parsed = LegionWaitSignalDelivery.safeParse(signal);
  return parsed.success ? parsed.data : undefined;
}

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
    `Your turn ended with ${work} still owed: the Legion daemon's record holds it open for your ` +
    "role. If that work is done, call the `legion` tool now with op `handoff_complete` and the " +
    "fields your role's instructions give. If you are waiting on something (CI, a review, a " +
    "person), call the `legion` tool once with op `declare_wait`, naming what you wait on in " +
    "`waiting_on` and when to look again in `wake_at`: the wait ends at that time or when new " +
    "work comes, and this reminder does not come while it stands. If the daemon refuses your " +
    "`handoff_complete` `HANDOFF_NOT_CURRENT_PHASE` or `HANDOFF_NOT_CURRENT_STEP`, do nothing more for that work: the daemon " +
    "sends you any next task itself. If it refuses your check report `CHECK_NOT_OPEN`, read its " +
    "answer: when the answer says that the issue has no open production check, do nothing more " +
    "for that report, and when the answer names an open check that opened at another time than " +
    "the `check_opened_at` you gave, report again with `check_opened_at` and `look_id` from your " +
    "newest task of that check's current look, which the answer names, or, if you hold no task " +
    "of that look, do nothing more for that report, since the daemon sends you any next task of " +
    "the check itself. If it refuses your " +
    "check report `CHECK_LOOK_NOT_OPEN`, the `look_id` you gave is not the id of the current " +
    "look: if your newest task of that check's current look, which the answer names, gives a " +
    "`look_id` other than the one you gave, report again with `check_opened_at` and `look_id` " +
    "from that task, and otherwise do nothing more for that report, since the daemon sends you " +
    "any next task of the check itself. If it answers `HANDOFF_ALREADY_RECORDED` while this " +
    "reminder still comes, it keeps the refusal of an earlier completion at the same commit and " +
    "took none: read your record with the `legion` tool's `read_record` and the refusal your " +
    "first completion got, and tell your architect. This reminder repeats at the end of every " +
    "turn for as long as the daemon's record holds that work open."
  );
}

const TEXT_TOOL_CALL =
  "Your last message holds a tool call written as text, so it did not run: make it a real tool call. ";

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
  readonly signal?: LegionWaitEvent;
}

export interface PhaseStallEntry {
  readonly state: RecordedPhaseStall;
  readonly count: number;
  readonly reported: boolean;
  readonly reportKey?: string;
  readonly lastMessage?: string;
  readonly waitId?: string;
  readonly taskWait?: true;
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
      const signal = LegionWaitSignalDelivery.safeParse(
        "signal" in report ? report.signal : undefined
      );
      unsentNews.push({
        waitId: report.waitId,
        ...(deliveryKey === undefined ? {} : { deliveryKey }),
        ...(signal.success ? { signal: signal.data } : {}),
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
    ...(waitId !== undefined && "taskWait" in data && data.taskWait === true
      ? { taskWait: true }
      : {}),
    ...(unsentNews.length === 0 ? {} : { unsentNews }),
  };
}

export function restorePhaseStallEntry(branch: readonly unknown[]): PhaseStallEntry | undefined {
  return phaseStallEntryFrom(lastPhaseStallData(branch));
}
