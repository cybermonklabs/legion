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
import { subjectsOverlap } from "@legion/envoy-client/stream-topics";

/**
 * Classify an inbound event delivered to a Legion controller. The controller is told the requests
 * addressed to it and the events of the topics it subscribed to itself. The Envoy entry drops
 * everything else before the inbox, any card, turn or side turn, so no path of delivery shows the
 * model what this drops.
 *
 * - `daemon`: a daemon's wake or escalation: a message that names no source session, on the
 *   controller's own session subject or role topic, or on the project controller topic of an older
 *   daemon. A notice the daemon marks as an alert is dropped: alerts go to the deployment's alert
 *   route.
 * - `person`: input a person wrote, a status change among them. The Envoy entry checks a targeted
 *   Dispatch message or comment against the copy that Dispatch stored before it hands it on.
 * - `agent`: a request another agent addressed to the controller (`ControllerAddress`): a
 *   session's Envoy message on the controller's own session subject or on its role topic, and a
 *   Dispatch event no person wrote that targets or mentions the controller's role or session.
 * - `subscribed`: an event on a topic the controller subscribed to itself
 *   (`ControllerAddress.ownTopics`), such as a push to a lock branch, that no rule above lets
 *   through.
 * - `drop`: anything else, with why: a GitHub event on a topic the controller did not subscribe
 *   to, Envoy's own notice, a Slack post that is no person's new message, and an agent's message
 *   or Dispatch event not addressed to the controller.
 */
export type ControllerInbound =
  | { readonly kind: "daemon" }
  | { readonly kind: "person" }
  | { readonly kind: "agent" }
  | { readonly kind: "subscribed" }
  | { readonly kind: "drop"; readonly why: string };

/** Who a request must name to be addressed to the controller, and what it subscribed to. */
export interface ControllerAddress {
  /** The controller's session id. */
  readonly session: string;
  /** The controller role the session holds, in either form (`legion-<project>-controller` or
   *  `<PROJECT>.legion-<project>-controller`); undefined while it holds none. */
  readonly role: string | undefined;
  /** The topics the session subscribed to itself: none it follows only for its role. */
  readonly ownTopics: readonly string[];
}

/**
 * Whether `topic` is the controller topic of a daemon from before the controller's role topic,
 * `notifications.legion.<project>.controller` (`legionControllerNoticeSubject`).
 */
function olderControllerLane(topic: string): boolean {
  if (!topic.startsWith(LEGION_NOTICE_TOPIC_PREFIX)) return false;
  const rest = topic.slice(LEGION_NOTICE_TOPIC_PREFIX.length).split(".");
  return rest.length === 2 && rest[1] === "controller";
}

/** Whether `topic` is the topic of the role the session holds, in any form. */
function roleTopic(topic: string, address: ControllerAddress): boolean {
  return (
    address.role !== undefined &&
    topicForms(topic).includes(`${ROLE_TOPIC_PREFIX}${canonicalRole(address.role).name}`)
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

/** What the event's source alone makes it to the controller, before its own topics are read. */
function bySource(rendered: RenderInboundResult, address: ControllerAddress): ControllerInbound {
  const envelope = rendered.envelope;
  if (envelope === undefined) return { kind: "drop", why: "an event with no envelope" };
  switch (envelope.source) {
    case "dispatch": {
      const actor = rendered.dispatchActor;
      if (actor?.kind === "user" && actor.act === undefined) return { kind: "person" };
      if (mentionsController(rendered, envelope.payload, address)) return { kind: "agent" };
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
      return {
        kind: "drop",
        why: "a GitHub event on a topic this controller did not subscribe to",
      };
    case "envoy":
      return { kind: "drop", why: "Envoy's own notice" };
    default: {
      if (Object.hasOwn(PERSON_SOURCES, envelope.source)) return { kind: "person" };
      const topic = envelope.topic ?? "";
      const addressed =
        topicForms(topic).includes(`notifications.agent.${address.session}`) ||
        roleTopic(topic, address);
      if ((envelope.source_session ?? "") !== "") {
        return addressed
          ? { kind: "agent" }
          : { kind: "drop", why: "an agent's message not addressed to this controller" };
      }
      if (!addressed && !olderControllerLane(topic)) {
        return { kind: "drop", why: "a message with no sender on no lane of this controller" };
      }
      const payload = parsed(envelope.payload);
      if (payload?.origin === "daemon" && payload.class === "alert") {
        return { kind: "drop", why: "a daemon alert, which goes to the deployment's alert route" };
      }
      return { kind: "daemon" };
    }
  }
}

/**
 * What `rendered`, one inbound event delivered on `subject` to the Legion controller `address`
 * names, is to that session (`ControllerInbound`). An event delivered on the session's own
 * subject or on a role topic is judged by whom it is addressed to alone: the session follows its
 * own subject for its messages, not for every event that reaches it there.
 */
export function controllerInbound(
  rendered: RenderInboundResult,
  subject: string,
  address: ControllerAddress
): ControllerInbound {
  const inbound = bySource(rendered, address);
  if (
    inbound.kind !== "drop" ||
    rendered.envelope === undefined ||
    subject.startsWith(ROLE_TOPIC_PREFIX) ||
    topicForms(subject).includes(`notifications.agent.${address.session}`)
  ) {
    return inbound;
  }
  const subscribed = address.ownTopics.some((own) =>
    topicForms(own).some((form) => subjectsOverlap(form, subject))
  );
  return subscribed ? { kind: "subscribed" } : inbound;
}
