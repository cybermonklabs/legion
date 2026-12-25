import { MOVED_SESSION_REASON } from "@legion/contracts/agent-stream";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import { parseFrameJSON } from "@legion/envoy-client/frame-json";
import type { UserInputResult } from "@legion/pi-shared/pi-types";
import { z } from "zod";
import { customData } from "./custom-entry";
import { grownFold } from "./grown-fold";

export interface AcceptedUserTurn {
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
}

const CommentOwnerFrameSchema = z.object({
  event: z.object({
    payload: z.object({
      direct_session_id: z.string().nullish(),
      issue_key: z.string().nullish(),
      artifact_id: z.string().nullish(),
    }),
  }),
});

export function withAnswerRoute(rendered: RenderInboundResult): RenderInboundResult {
  const { delivery } = rendered;
  const payload = rendered.envelope?.payload;
  if (delivery?.resource !== "comment" || delivery.direct === true || payload === undefined) {
    return rendered;
  }
  let frame: unknown;
  try {
    frame = parseFrameJSON(payload);
  } catch {
    return rendered;
  }
  const owner = CommentOwnerFrameSchema.safeParse(frame);
  if (!owner.success) return rendered;
  const { direct_session_id, issue_key, artifact_id } = owner.data.event.payload;
  if (direct_session_id != null || issue_key != null || artifact_id != null) return rendered;
  return {
    ...rendered,
    delivery: {
      ...delivery,
      direct: true,
      replyPath: `/api/v1/comments/${encodeURIComponent(delivery.id)}/direct-replies`,
    },
  };
}

export function isTargetedPost(
  delivery: DispatchDelivery | undefined
): delivery is DispatchDelivery {
  return delivery?.resource === "message" || delivery?.direct === true;
}

export function recordsTake(delivery: DispatchDelivery | undefined): delivery is DispatchDelivery {
  return delivery !== undefined;
}

export const MOVED_BTW_REFUSAL = `The message was not sent: ${MOVED_SESSION_REASON}`;

export const MOVED_COMMAND_REFUSAL =
  "The message was not sent: this session closed before the command ran.";

export const HANDLED_ATTEMPT_ENTRY = "envoy-dispatch-handled-attempt";

export function handledAttemptKey(messageId: string, attempt: number): string {
  return `${messageId}#${attempt}`;
}

function handledRecord(
  entry: unknown
): { readonly messageId: string; readonly attempt: number } | undefined {
  const data = customData(entry, HANDLED_ATTEMPT_ENTRY);
  if (typeof data !== "object" || data === null) return undefined;
  if (!("message_id" in data) || typeof data.message_id !== "string") return undefined;
  if (!("attempt" in data) || typeof data.attempt !== "number") return undefined;
  return { attempt: data.attempt, messageId: data.message_id };
}

const handled = grownFold(
  () => ({ attempts: new Set<string>(), messages: new Set<string>() }),
  (state, entry) => {
    const record = handledRecord(entry);
    if (record === undefined) return;
    state.attempts.add(handledAttemptKey(record.messageId, record.attempt));
    state.messages.add(record.messageId);
  }
);

export function handledAttempts(entries: readonly unknown[]): Set<string> {
  return new Set(handled(entries).attempts);
}

export function handledMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return handled(entries).messages;
}

export type TypedInputOutcome =
  | UserInputResult
  | { readonly error: string }
  | { readonly hostVersion: string };

export function slashCommandFrom(text: string): string | undefined {
  return /^\/\S+/.exec(text)?.[0];
}

export function typedInputReply(text: string, outcome: TypedInputOutcome): string | undefined {
  const typed = slashCommandFrom(text);
  const command = typed ?? "This message";
  if ("error" in outcome) return `${command} was not run: ${outcome.error}`;
  if ("hostVersion" in outcome) {
    return typed === undefined
      ? undefined
      : `${typed} was not run: this session's agent, version ${outcome.hostVersion}, cannot run commands sent from Dispatch; nothing was sent.`;
  }
  if (outcome.handled === "withdrawn") return undefined;
  if (outcome.handled === "terminal-only") {
    return `${command} runs only in the session's own terminal; nothing was sent.`;
  }
  if (outcome.handled === "unavailable") {
    return `${command} was not run: this session's host cannot run typed input from Dispatch; nothing was sent.`;
  }
  return outcome.output?.trim() ? outcome.output : undefined;
}
