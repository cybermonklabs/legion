import {
  AskEventPayloadSchema,
  CommentEventPayloadSchema,
  canonicalRole,
  LEGION_NOTICE_TOPIC_PREFIX,
  MessageEventPayloadSchema,
  ROLE_TOPIC_PREFIX,
  readDispatchPayload,
  topicForms,
} from "@legion/contracts";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";
import { parseFrameJSON } from "@legion/envoy-client/frame-json";

/**
 * Classify an inbound event delivered to a Legion controller. The controller is told daemon
 * wakes and escalations, a person's input, and a request another agent addressed to it: a direct
 * Envoy message to its session, a message on its role topic, and a Dispatch event that mentions
 * its role or its session. A daemon notice reaches it only as the notice the daemon answers on
 * read-back, and never one the daemon answers as an alert (`readBackTold`): alerts go to the
 * deployment's alert route. GitHub events, a watched workflow's runs among them, a bot's Slack
 * post, Envoy's own notices, and every other agent's message or Dispatch event that is not
 * addressed to the controller stop here, before the event is recorded in the inbox, before any
 * card, turn or side turn, so no path of delivery shows the model what this drops.
 *
 * - `daemon`: a hint that the daemon published a notice to the controller under `key`, the outbox
 *   key its payload names (`origin: "daemon"`, `key: "legion-outbox:<id>"`, written by the
 *   daemon's outbox at publish), on a message that names no source session. The hint proves
 *   nothing: the listener stamps every publish that names no source `agent`, the daemon's too, and
 *   a session can write the same shape. The Envoy entry reads the notice under `key` back from the
 *   daemon with the controller's grant and shows the session that notice alone, never the hint,
 *   and none the daemon answers as an alert (`readBackTold`).
 * - `unmarked`: a message that names no source session, on a lane a daemon publishes controller
 *   notices on (`controllerNoticeLane`), without the daemon's mark: the shape of every controller
 *   notice a daemon publishes that serves no read-back of its notices. The Envoy entry asks the
 *   controller's reader whether the daemon serves the read-back: where it does not, the message
 *   is shown as it came, as every controller was shown such a notice before the read-back; where
 *   it does, the message is dropped, since that daemon marks every notice it publishes.
 * - `person`: input a person wrote, a status change among them, which reaches the controller as
 *   context. The Envoy entry checks a targeted Dispatch message or comment against the copy that
 *   Dispatch stored before it hands it on.
 * - `agent`: a request another agent addressed to the controller (`ControllerAddress`): a
 *   session's Envoy message on the controller's own session subject or on its role topic, and a
 *   Dispatch event no person wrote that targets or mentions the controller's role or session. It
 *   reaches the controller as it reaches any other session, on a card that names who sent it; a
 *   session's message that copies the daemon's mark is one of these, never a hint.
 * - `drop`: anything else, with why.
 */
export type ControllerInbound =
  | { readonly kind: "daemon"; readonly key: string }
  | { readonly kind: "unmarked" }
  | { readonly kind: "person" }
  | { readonly kind: "agent" }
  | { readonly kind: "drop"; readonly why: string };

/** Who a request must name to be addressed to the controller. */
export interface ControllerAddress {
  /** The controller's session id. */
  readonly session: string;
  /** The controller role the session holds, in either form (`legion-<project>-controller` or
   *  `<PROJECT>.legion-<project>-controller`); undefined while it holds none. */
  readonly role: string | undefined;
}

/** The outbox key a daemon notice is published under (the daemon's record.OutboxKey). */
const DAEMON_NOTICE_KEY = /^legion-outbox:[1-9][0-9]*$/;

/** A project's controller role (`controllerToken` of `@legion/contracts`). */
const CONTROLLER_ROLE = /^legion-[a-z0-9]+-controller$/;

/**
 * Whether `topic` is a lane a daemon publishes controller notices on: a controller's role topic,
 * `notifications.role.legion-<project>-controller` in either of its forms (`roleTopic` and
 * `roleSubject`), or the controller topic of a daemon from before the controller's role topic,
 * `notifications.legion.<project>.controller` (`legionControllerNoticeSubject`).
 */
function controllerNoticeLane(topic: string): boolean {
  if (topic.startsWith(ROLE_TOPIC_PREFIX)) {
    return CONTROLLER_ROLE.test(canonicalRole(topic.slice(ROLE_TOPIC_PREFIX.length)).name);
  }
  const rest = topic.startsWith(LEGION_NOTICE_TOPIC_PREFIX)
    ? topic.slice(LEGION_NOTICE_TOPIC_PREFIX.length).split(".")
    : [];
  return rest.length === 2 && rest[1] === "controller";
}

/** Whether `topic` is the controller's own session subject, or its role's topic, in any form. */
function addressedTopic(topic: string, address: ControllerAddress): boolean {
  const forms = topicForms(topic);
  if (forms.includes(`notifications.agent.${address.session}`)) return true;
  return (
    address.role !== undefined &&
    forms.includes(`${ROLE_TOPIC_PREFIX}${canonicalRole(address.role).name}`)
  );
}

/** Whether a Dispatch target (`session:<id>`, `role:<role>`) names the controller. */
function addressedTarget(target: string, address: ControllerAddress): boolean {
  if (target === `session:${address.session}`) return true;
  return (
    address.role !== undefined &&
    target.startsWith("role:") &&
    canonicalRole(target.slice("role:".length)).name === canonicalRole(address.role).name
  );
}

/**
 * Whether a Dispatch frame, `payload` being the envelope's payload text, targets or mentions the
 * controller: a targeted delivery, a message aimed at it or a reply in a thread aimed at it, a
 * comment that mentions its role or its session, or an answer whose text names it
 * (`named_targets`, the parties Dispatch's outbox sends the answer to). Dispatch relays a targeted
 * frame only to the session it targets or its role's holder, so a targeted delivery is addressed
 * to the controller, and so is one the renderer could not read (`rejectedDelivery`), which the
 * Envoy entry then refuses by name as every session does.
 */
function mentionsController(
  rendered: RenderInboundResult,
  payload: string | undefined,
  address: ControllerAddress
): boolean {
  if (rendered.delivery !== undefined || rendered.rejectedDelivery !== undefined) return true;
  const frame = parsed(payload);
  if (frame === undefined) return false;
  const reading = readDispatchPayload(frame);
  if (reading.kind !== "event") return false;
  const { event } = reading;
  const targets: (string | null | undefined)[] = [];
  if (event.type.startsWith("message.")) {
    const message = MessageEventPayloadSchema.safeParse(event.payload);
    if (message.success) targets.push(message.data.target, message.data.thread_target);
  } else if (event.type.startsWith("comment.")) {
    const comment = CommentEventPayloadSchema.safeParse(event.payload);
    for (const mention of comment.success ? (comment.data.mentions ?? []) : []) {
      if (mention.session_id === address.session) return true;
      targets.push(mention.target);
    }
  } else if (event.type === "ask.answered") {
    const answer = AskEventPayloadSchema.safeParse(event.payload);
    if (answer.success) targets.push(...(answer.data.named_targets ?? []));
  }
  return targets.some((target) => target != null && addressedTarget(target, address));
}

/** The Envoy sources only a person writes through. */
const PERSON_SOURCES: Readonly<Record<string, true>> = {
  human: true,
  whatsapp: true,
  ghostwispr: true,
};

/** The Slack subtypes of a message a person wrote: a new message, a thread reply sent to the
 *  channel too, and a message with a file. An edit, a deletion and every bot's message are not. */
const PERSON_SLACK_SUBTYPES: Readonly<Record<string, true>> = {
  "": true,
  thread_broadcast: true,
  file_share: true,
};

function parsed(text: string | undefined): Record<string, unknown> | undefined {
  if (text === undefined) return undefined;
  try {
    const value: unknown = parseFrameJSON(text);
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

function text(value: unknown): string {
  return typeof value === "string" ? value : "";
}

/**
 * What `rendered`, one inbound event delivered to the Legion controller `address` names, is to
 * that session (`ControllerInbound`).
 */
export function controllerInbound(
  rendered: RenderInboundResult,
  address: ControllerAddress
): ControllerInbound {
  const envelope = rendered.envelope;
  if (envelope === undefined) return { kind: "drop", why: "an event with no envelope" };
  switch (envelope.source) {
    case "dispatch": {
      const actor = rendered.dispatchActor;
      if (actor?.kind === "user" && actor.act === undefined) return { kind: "person" };
      if (mentionsController(rendered, envelope.payload, address)) {
        return { kind: "agent" };
      }
      return {
        kind: "drop",
        why: "a Dispatch event no person wrote that does not name this controller",
      };
    }
    case "slack": {
      const payload = parsed(envelope.payload);
      if (
        payload === undefined ||
        text(payload.user_id) === "" ||
        text(payload.bot_id) !== "" ||
        !Object.hasOwn(PERSON_SLACK_SUBTYPES, text(payload.subtype))
      ) {
        return { kind: "drop", why: "a Slack event that is no person's new message" };
      }
      return { kind: "person" };
    }
    case "github":
      return { kind: "drop", why: "a GitHub event" };
    case "envoy":
      return { kind: "drop", why: "Envoy's own notice" };
    default: {
      if (Object.hasOwn(PERSON_SOURCES, envelope.source)) return { kind: "person" };
      const payload = parsed(envelope.payload);
      const key = text(payload?.key);
      const unsourced = (envelope.source_session ?? "") === "";
      if (payload?.origin === "daemon" && unsourced && DAEMON_NOTICE_KEY.test(key)) {
        return { kind: "daemon", key };
      }
      if (payload?.origin !== "daemon" && unsourced && controllerNoticeLane(envelope.topic ?? "")) {
        return { kind: "unmarked" };
      }
      if (!unsourced && addressedTopic(envelope.topic ?? "", address)) return { kind: "agent" };
      return {
        kind: "drop",
        why: "a message not addressed to this controller, or a daemon notice that names no key",
      };
    }
  }
}

/**
 * Whether `notice`, the notice the daemon answered on read-back for a daemon hint's key
 * (`readControllerNotice`), is one a Legion controller is told: a wake or an escalation, never an
 * alert (`class: "alert"`), which an older daemon may publish to the controller. The class read
 * is the daemon's own answer for the key, never the hint's, which any session can write.
 */
export function readBackTold(notice: Readonly<Record<string, unknown>>): boolean {
  return notice.class !== "alert";
}
