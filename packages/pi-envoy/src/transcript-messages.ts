import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream";
import { ANSWERS_SENT_ENTRY, isAnswersSent } from "./session-answers-context";

/** The main context hook records that it inserted the skill, never the skill itself. */
export const DISPATCH_FIRST_ENTRY = "envoy-dispatch-first";

function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)
    : undefined;
}

export function transcriptEntryId(entry: unknown): string | undefined {
  const id = fields(entry)?.id;
  return typeof id === "string" && id !== "" ? id : undefined;
}

function entryTime(entry: Record<string, unknown>): number {
  return typeof entry.timestamp === "string" ? Date.parse(entry.timestamp) : Number.NaN;
}

/** Visible Envoy cards use their existing sender and Dispatch message deduplication path. */
function isDisplayedEnvoyCard(message: Record<string, unknown>): boolean {
  return message.customType === "envoy-message" && message.display === true;
}

/** Host roles handled by the ordinary publisher, not the branch-event reader. */
export function ordinaryStreamMessage(raw: unknown): boolean {
  const message = fields(raw);
  if (message === undefined) return false;
  switch (message.role) {
    case "assistant":
    case "toolResult":
      return true;
    case "user":
      return message.attribution !== "agent" && message.synthetic !== true;
    case "custom":
      return isDisplayedEnvoyCard(message);
    default:
      return false;
  }
}

/** The pinned host persists legacy hooks as custom messages too. Unknown plug-ins get a label,
 *  not arbitrary content; only visible announcements with a known producer may carry text. */
function customEventSource(message: Record<string, unknown>) {
  if (isDisplayedEnvoyCard(message)) return undefined;
  if (message.customType === "envoy-message") {
    // Dispatch already draws a stored delivery or the report it produced.
    const dispatchId = fields(message.details)?.dispatchMessageId;
    if (typeof dispatchId === "string" && dispatchId !== "") return undefined;
  }
  const { origin, public: visible } = customOrigin(message.customType);
  return { origin, showContent: visible === true && message.display === true };
}

function customOrigin(type: unknown): { readonly origin: string; readonly public?: true } {
  switch (type) {
    case "async-result":
      return { origin: "Oh My Pi background result", public: true };
    case "legion-workspace-recreated":
      return { origin: "Legion workspace notice", public: true };
    case "tool-roster-notice":
      return { origin: "Oh My Pi tool roster notice", public: true };
    case "envoy-message":
      return { origin: "Envoy notice" };
    case "dispatch-ask-reminder":
      return { origin: "Envoy Dispatch ask reminder" };
    case "continue-reminder":
      return { origin: "Oh My Pi continued-turn reminder" };
    default:
      return { origin: "Oh My Pi plug-in or hook context" };
  }
}

/** A host transcript entry with no ordinary stream frame. Use the journal entry's id both live
 *  and after a process restart. Do not read model-only text, file data, command output, or
 *  metadata that could contain secrets. */
function transcriptEvent(entry: Record<string, unknown>): AgentStreamEvent | undefined {
  let origin: string;
  let publicBody: Record<string, unknown> | undefined;
  switch (entry.type) {
    case "message": {
      const message = fields(entry.message);
      if (message === undefined) return undefined;
      switch (message.role) {
        case "developer":
          origin = "Oh My Pi developer context";
          break;
        case "hookMessage":
          origin = "Oh My Pi hook context";
          break;
        case "custom": {
          // Native migration keeps the entry id but changes the nested hook role to `custom`.
          const source = customEventSource(message);
          if (source === undefined) return undefined;
          origin = source.origin;
          if (source.showContent) publicBody = message;
          break;
        }
        case "user":
          if (ordinaryStreamMessage(message)) return undefined;
          origin = "Oh My Pi generated input";
          break;
        case "bashExecution":
        case "pythonExecution":
          if (message.excludeFromContext) return undefined;
          origin =
            message.role === "bashExecution"
              ? "Oh My Pi shell execution"
              : "Oh My Pi Python execution";
          break;
        case "fileMention":
          origin = "Oh My Pi file mention";
          break;
        default:
          return undefined;
      }
      break;
    }
    case "custom_message": {
      const source = customEventSource(entry);
      if (source === undefined) return undefined;
      origin = source.origin;
      if (source.showContent) publicBody = entry;
      break;
    }
    case "branch_summary":
      if (typeof entry.summary !== "string" || entry.summary === "") return undefined;
      origin = "Oh My Pi branch summary";
      break;
    case "compaction":
      origin = "Oh My Pi compaction summary";
      break;
    case "custom":
      switch (entry.customType) {
        case DISPATCH_FIRST_ENTRY:
          origin = "Envoy Dispatch instructions";
          break;
        case ANSWERS_SENT_ENTRY:
          if (!isAnswersSent(entry.data)) return undefined;
          origin = "Envoy Dispatch answers context";
          break;
        case "date-cwd-reminder":
          origin = "Oh My Pi date and directory reminder";
          break;
        case "experimental_context_notes": {
          const data = fields(entry.data);
          if (data?.version !== 1 || typeof data.text !== "string" || data.text === "") {
            return undefined;
          }
          origin = "Oh My Pi context notes";
          break;
        }
        default:
          return undefined;
      }
      break;
    default:
      return undefined;
  }
  const id = transcriptEntryId(entry);
  // A queued execution can finish in one turn and enter the transcript in a later turn.
  const timestamp = entryTime(entry);
  if (id === undefined || !Number.isFinite(timestamp)) {
    return undefined;
  }
  // Dispatch-first has one wire row per conversation. The host still supplies its journal
  // identity and time, just as it does for other event rows.
  const event = {
    id:
      entry.type === "custom" && entry.customType === DISPATCH_FIRST_ENTRY
        ? "omp:dispatch-first"
        : `omp:${id}`,
    origin,
    role: "event",
    timestamp,
  } as const;
  if (publicBody === undefined) return event;
  const body = publicBody;
  return {
    ...event,
    get content(): unknown {
      return body.content;
    },
  };
}

/** Project one journal record, sharing the ordinary message keys with live notifications. */
export function transcriptMessage(raw: unknown): unknown {
  const entry = fields(raw);
  if (entry === undefined) return undefined;
  const message = entry.type === "message" ? entry.message : undefined;
  if (ordinaryStreamMessage(message)) return message;
  if (entry.type === "custom_message" && isDisplayedEnvoyCard(entry)) {
    const timestamp = entryTime(entry);
    if (!Number.isFinite(timestamp)) return undefined;
    return {
      customType: entry.customType,
      display: true,
      role: "custom",
      timestamp,
      ...(typeof entry.tag === "string" && { tag: entry.tag }),
      get content(): unknown {
        return entry.content;
      },
      get details(): unknown {
        return entry.details;
      },
    };
  }
  return transcriptEvent(entry);
}

/** Project the retained branch oldest first. Compaction may cut off the instructions marker,
 *  but it does not start a new conversation. Read only marker metadata before the cut. */
export function transcriptMessages(
  branch: readonly unknown[],
  live: readonly unknown[]
): { readonly messages: unknown[]; readonly hasDispatchFirst: boolean } {
  const messages: unknown[] = [];
  let hasDispatchFirst = false;
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type === "reset_boundary") break;
    if (entry?.type !== "custom" || entry.customType !== DISPATCH_FIRST_ENTRY) continue;
    const marker = transcriptEvent(entry);
    if (marker === undefined) continue;
    if (index < branch.length - live.length) messages.push(marker);
    hasDispatchFirst = true;
    break;
  }
  for (const entry of live) {
    const message = transcriptMessage(entry);
    if (message !== undefined) messages.push(message);
  }
  return { hasDispatchFirst, messages };
}
