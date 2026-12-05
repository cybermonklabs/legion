import { LEGION_NOTICE_TOPIC_PREFIX, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";
import { type CapturedRequest, capturedRequest } from "@legion/pi-shared/controller-requests";

/**
 * Classify an inbound event delivered to a Legion controller. The
 * controller is told daemon wakes, escalations and a person's input, and nothing else. An alert
 * reaches it only as a daemon notice the daemon answers on read-back, which a daemon publishes
 * only while its alert route has no topic; with one, the deployment posts the alert to Slack.
 * Other agents' messages, other controllers' messages and GitHub events stop here, before the
 * event is recorded in the inbox, before any card, turn or side turn, so no path of delivery
 * shows the model what this drops. A run of a watched workflow its registration names is the
 * Envoy entry's to let through (`watchedRun`), never this classifier's.
 *
 * - `daemon`: a hint that the daemon published a notice to the controller under `key`, the outbox
 *   key its payload names (`origin: "daemon"`, `key: "legion-outbox:<id>"`, written by the
 *   daemon's outbox at publish), on a message that names no source session. The hint proves
 *   nothing: the listener stamps every publish that names no source `agent`, the daemon's too, and
 *   a session can write the same shape. The Envoy entry reads the notice under `key` back from the
 *   daemon with the controller's grant and shows the session that notice alone, never the hint.
 * - `unmarked`: a message that names no source session, on a lane a daemon publishes controller
 *   notices on (`controllerNoticeLane`), without the daemon's mark: the shape of every controller
 *   notice a daemon publishes that serves no read-back of its notices. The Envoy entry asks the
 *   controller's reader whether the daemon serves the read-back: where it does not, the message
 *   is shown as it came, as every controller was shown such a notice before the read-back; where
 *   it does, the message is dropped, since that daemon marks every notice it publishes.
 * - `person`: input a person wrote. `request` is the request it carries, which pi-legion adds to
 *   the project's request list; it is absent for a person's act that carries no words of theirs,
 *   such as a status change, which reaches the controller as context.
 * - `drop`: anything else, with why.
 */
export type ControllerInbound =
  | { readonly kind: "daemon"; readonly key: string }
  | { readonly kind: "unmarked" }
  | { readonly kind: "person"; readonly request?: CapturedRequest }
  | { readonly kind: "drop"; readonly why: string };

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
    return CONTROLLER_ROLE.test(topic.slice(ROLE_TOPIC_PREFIX.length).split(".").at(-1) ?? "");
  }
  const rest = topic.startsWith(LEGION_NOTICE_TOPIC_PREFIX)
    ? topic.slice(LEGION_NOTICE_TOPIC_PREFIX.length).split(".")
    : [];
  return rest.length === 2 && rest[1] === "controller";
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

/** The Dispatch events whose words are a person's request: what they wrote to the controller. */
const REQUEST_EVENTS: Readonly<Record<string, "message" | "comment" | "ask">> = {
  "message.created": "message",
  "comment.created": "comment",
  "ask.answered": "ask",
};

function parsed(text: string | undefined): Record<string, unknown> | undefined {
  if (text === undefined) return undefined;
  try {
    const value: unknown = JSON.parse(text);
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

/** The request a person's Dispatch event carries, or undefined for one that carries no words. */
function dispatchRequest(
  rendered: RenderInboundResult,
  person: string,
  at: string
): CapturedRequest | undefined {
  const frame = parsed(rendered.envelope?.payload);
  const event = parsed(JSON.stringify(frame?.event ?? frame));
  const kind = REQUEST_EVENTS[text(event?.type)];
  if (event === undefined || kind === undefined) return undefined;
  const payload = (event.payload ?? {}) as Record<string, unknown>;
  const id = text(payload.id);
  if (id === "") return undefined;
  const issue = text(event.issue_key);
  const answer = (payload.answer ?? {}) as Record<string, unknown>;
  const words = kind === "ask" ? text(answer.text) : text(payload.body);
  return capturedRequest({
    key: `dispatch:${kind}:${id}`,
    link: issue === "" ? `Dispatch ${kind} ${id}` : `dispatch://${issue}/${kind}/${id}`,
    origin: "dispatch",
    person,
    at,
    text: words === "" ? rendered.content : words,
  });
}

/**
 * What `rendered`, one inbound event delivered to a Legion controller's session, is to that
 * session (`ControllerInbound`). `now` is when it arrived, in ms since the epoch, which a request
 * records.
 */
export function controllerInbound(rendered: RenderInboundResult, now: number): ControllerInbound {
  const envelope = rendered.envelope;
  if (envelope === undefined) return { kind: "drop", why: "an event with no envelope" };
  const at = new Date(now).toISOString();
  switch (envelope.source) {
    case "dispatch": {
      const actor = rendered.dispatchActor;
      if (actor?.kind !== "user" || actor.act !== undefined) {
        return { kind: "drop", why: "a Dispatch event no person wrote" };
      }
      const request = dispatchRequest(rendered, `user:${actor.id}`, at);
      return request === undefined ? { kind: "person" } : { kind: "person", request };
    }
    case "slack": {
      const payload = parsed(envelope.payload);
      const user = text(payload?.user_id);
      if (
        payload === undefined ||
        user === "" ||
        text(payload.bot_id) !== "" ||
        !Object.hasOwn(PERSON_SLACK_SUBTYPES, text(payload.subtype))
      ) {
        return { kind: "drop", why: "a Slack event that is no person's new message" };
      }
      const key = `slack:${text(payload.team_id)}/${text(payload.channel_id)}/${text(payload.ts)}`;
      return {
        kind: "person",
        request: capturedRequest({
          key,
          link: key,
          origin: "slack",
          person: `slack:${user}`,
          at,
          text: text(payload.text) || rendered.content,
        }),
      };
    }
    case "github":
      return { kind: "drop", why: "a GitHub event" };
    case "envoy":
      return { kind: "drop", why: "Envoy's own notice" };
    default: {
      if (Object.hasOwn(PERSON_SOURCES, envelope.source)) {
        const key = `${envelope.source}:${envelope.event_id}`;
        return {
          kind: "person",
          request: capturedRequest({
            key,
            link: key,
            origin: envelope.source,
            person: envelope.source,
            at,
            text: envelope.payload ?? rendered.content,
          }),
        };
      }
      const payload = parsed(envelope.payload);
      const key = text(payload?.key);
      const unsourced = (envelope.source_session ?? "") === "";
      if (payload?.origin === "daemon" && unsourced && DAEMON_NOTICE_KEY.test(key)) {
        return { kind: "daemon", key };
      }
      if (payload?.origin !== "daemon" && unsourced && controllerNoticeLane(envelope.topic ?? "")) {
        return { kind: "unmarked" };
      }
      return { kind: "drop", why: "another agent's message, or a daemon notice that names no key" };
    }
  }
}
