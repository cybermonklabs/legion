import { MOVED_SESSION_REASON } from "@legion/contracts/agent-stream";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import { parseFrameJSON } from "@legion/envoy-client/frame-json";
import type { UserInputResult } from "@legion/pi-shared/pi-types";
import { z } from "zod";
import { customData } from "./custom-entry";
import { grownFold } from "./grown-fold";

/**
 * A person's direct message or post from Dispatch's Agents page, delivered as the session's own
 * user turn (LEGION-394): the message a person types at the terminal, not an Envoy card. The frame
 * that says a person wrote it is not proof of that: the listener takes an envelope's source from
 * whoever sends it, and every session holds that token. So the session takes the turn only once
 * Dispatch records that this session accepted that very attempt
 * (`POST /api/v1/messages/{id}/deliveries/{attempt}/accept` for a message,
 * `PUT /api/v1/comments/{id}/deliveries/{attempt}/state` for a post of the session's direct
 * conversation): only that take's success makes a turn, and it answers the body Dispatch stored,
 * which is what the session injects. Those steps and their order are `acceptUserTurn`'s
 * (`./accept-user-turn`), written once for every host.
 *
 * What this file holds is what a host keeps of its own and hands to that step or says after it:
 * the attempts it already delivered, as a card or as a turn (`HANDLED_ATTEMPT_ENTRY`,
 * `handledAttemptKey`, `handledAttempts`), the route it answers a comment's attempt at
 * (`withAnswerRoute`), and what it answers a person on Dispatch for their typed text
 * (`typedInputReply`). A frame the accept does not make a turn keeps today's card, which is the
 * delivery.
 */

/** What an accepted attempt becomes: the body Dispatch stored, sent as Send (steer) or Aside,
 *  and the post it delivers, by its id, which tags its turn on the live stream: a message's id,
 *  or a comment's, which is the id a moved message keeps. */
export interface AcceptedUserTurn {
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
}

/** The members of a `comment.*` frame's payload that name what owns the comment. */
const CommentOwnerFrameSchema = z.object({
  event: z.object({
    payload: z.object({
      direct_session_id: z.string().nullish(),
      issue_key: z.string().nullish(),
      artifact_id: z.string().nullish(),
    }),
  }),
});

/**
 * `rendered` with the delivery a host answers marked `direct`, so `postDeliveryReply` answers it
 * at `POST /api/v1/comments/{id}/direct-replies`, where its `comment.*` frame's payload names a
 * session as the post's owner (`direct_session_id`, which the renderer already marks) or names no
 * owner at all: a carried post to a role that no session owns yet, whose attempt the listener
 * kept for the role. Every other comment, one whose payload names an issue or a document, is
 * answered at the comment reply route, as its delivery says already, and `rendered` comes back as
 * it was. Only those three members decide it: the event's header of a carried post names no
 * issue even where the post is on one, and the frame names no route.
 */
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

/** Whether `delivery` brings a post whose card or row a host tags with its id, as for a message: a
 *  message, as a process of a build before this release sends one, or a comment it answers at the
 *  direct-reply route (`withAnswerRoute`), a post of its direct conversation or a carried post to a
 *  role it holds. Its take is recorded as every delivery's is (`recordsTake`). */
export function isTargetedPost(
  delivery: DispatchDelivery | undefined
): delivery is DispatchDelivery {
  return delivery?.resource === "message" || delivery?.direct === true;
}

/** Whether a host records the take of `delivery`, by the post's id, when the session takes it as a
 *  card, an aside, a steer or a turn: every delivery, a comment that mentions the session on an
 *  issue or a document included, since a list read with `targeted_comments` marks each item the
 *  session's own attempt reached and holds it back until that take. */
export function recordsTake(delivery: DispatchDelivery | undefined): delivery is DispatchDelivery {
  return delivery !== undefined;
}

/** Refusal for a queued BTW that cannot start in the original session. */
export const MOVED_BTW_REFUSAL = `The message was not sent: ${MOVED_SESSION_REASON}`;

/** First reply for a confirmed slash command that did not reach the addressed session. */
export const MOVED_COMMAND_REFUSAL =
  "The message was not sent: this session closed before the command ran.";

/**
 * Transcript entry recording one attempt of a person's direct message this session delivered, as
 * a card or as a turn: `{ message_id, attempt }`. Written before the card or turn goes out and
 * read back from every entry of the session file, so a frame naming a delivered attempt - a
 * replay, or one forged inside the accept's minute - is a card with no accept call, even after a
 * restart or a switch to another branch of the tree.
 */
export const HANDLED_ATTEMPT_ENTRY = "envoy-dispatch-handled-attempt";

/** One attempt's key in the set of handled attempts: a message id and an attempt number. */
export function handledAttemptKey(messageId: string, attempt: number): string {
  return `${messageId}#${attempt}`;
}

/** The `{ message_id, attempt }` record `entry` holds when it is a `HANDLED_ATTEMPT_ENTRY`. */
function handledRecord(
  entry: unknown
): { readonly messageId: string; readonly attempt: number } | undefined {
  const data = customData(entry, HANDLED_ATTEMPT_ENTRY);
  if (typeof data !== "object" || data === null) return undefined;
  if (!("message_id" in data) || typeof data.message_id !== "string") return undefined;
  if (!("attempt" in data) || typeof data.attempt !== "number") return undefined;
  return { attempt: data.attempt, messageId: data.message_id };
}

/** What a session's entries record it handled (`handledRecord`), folded once as they grow: each
 *  attempt, by key, and each Dispatch message it is an attempt of. */
const handled = grownFold(
  () => ({ attempts: new Set<string>(), messages: new Set<string>() }),
  (state, entry) => {
    const record = handledRecord(entry);
    if (record === undefined) return;
    state.attempts.add(handledAttemptKey(record.messageId, record.attempt));
    state.messages.add(record.messageId);
  }
);

/** The attempts a session's entries record it handled (`HANDLED_ATTEMPT_ENTRY`), by key: a copy
 *  the caller may add to. */
export function handledAttempts(entries: readonly unknown[]): Set<string> {
  return new Set(handled(entries).attempts);
}

/** The Dispatch messages a session's entries record it handled an attempt of: among them, every
 *  message the session took as its typed turn, which the host tags with that message's id. */
export function handledMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return handled(entries).messages;
}

/** What became of a person's text sent to `pi.sendUserInput`: the host's answer, the error it
 *  failed with, or, on a host without the method, that host's version. A line the host is never
 *  handed - a `!command`, which the session runs itself - never reaches here: its report is the
 *  answer whole, and its caller posts it (`packages/pi-envoy/src/typed-shell.ts`). */
export type TypedInputOutcome =
  | UserInputResult
  | { readonly error: string }
  | { readonly hostVersion: string };

/** The command token at the start of the text, including its slash. */
export function slashCommandFrom(text: string): string | undefined {
  return /^\/\S+/.exec(text)?.[0];
}

/**
 * What the session answers on Dispatch for a person's text, or undefined when there is nothing to
 * say: a prompt, skill or command that printed nothing, and, on a host without `pi.sendUserInput`,
 * text that is not a command, which the caller sends as before. What a command printed is the
 * answer whether or not it then submitted a prompt (`/force:<tool> <prompt>` prints its
 * confirmation first). The attempt is already the session's user turn, so the answer is a reply
 * rather than an error, and the conversation shows it. The reply is written whole: Dispatch holds
 * it to its own bounds and refuses a longer one, and the caller posts that refusal.
 */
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
