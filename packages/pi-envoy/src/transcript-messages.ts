import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream";
import { ANSWERS_SENT_ENTRY, isAnswersSent } from "./session-answers-context";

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
export function transcriptEvent(raw: unknown): AgentStreamEvent | undefined {
  const entry = fields(raw);
  if (entry === undefined) return undefined;
  let origin: string;
  let showContent = false;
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
      if (isDisplayedEnvoyCard(entry)) return undefined;
      if (entry.customType === "envoy-message") {
        // Dispatch already draws a stored delivery or the report it produced.
        const dispatchId = fields(entry.details)?.dispatchMessageId;
        if (typeof dispatchId === "string" && dispatchId !== "") return undefined;
      }
      const source = customOrigin(entry.customType);
      origin = source.origin;
      showContent = source.public === true && entry.display === true;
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
  const event = { id: `omp:${id}`, origin, role: "event", timestamp } as const;
  if (!showContent) return event;
  return {
    ...event,
    get content(): unknown {
      return entry.content;
    },
  };
}

/** Project the retained branch oldest first. Let the publisher read the bodies of just the
 *  messages it keeps (except cards without ids, which read text for their identity). */
export function transcriptMessages(live: readonly unknown[]): unknown[] {
  const messages: unknown[] = [];
  for (const raw of live) {
    const entry = fields(raw);
    if (entry === undefined) continue;
    const message = entry.type === "message" ? entry.message : undefined;
    if (ordinaryStreamMessage(message)) {
      messages.push(message);
      continue;
    }
    if (entry.type === "custom_message" && isDisplayedEnvoyCard(entry)) {
      const timestamp = entryTime(entry);
      if (!Number.isFinite(timestamp)) continue;
      messages.push({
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
      });
      continue;
    }
    const event = transcriptEvent(entry);
    if (event !== undefined) messages.push(event);
  }
  return messages;
}
