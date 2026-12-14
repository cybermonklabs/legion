import { GITHUB_TOPIC_PREFIX } from "@legion/contracts";
import type { RenderInboundResult } from "@legion/envoy-client/delivery";

/**
 * Classify an inbound event delivered to a Legion controller. The controller is told every event
 * Envoy delivers to it, as it came; this only picks out the events that take a step first.
 *
 * - `person`: a Dispatch event a person wrote (actor kind `user` with no `act`). The Envoy entry
 *   checks a targeted Dispatch message or comment against the copy that Dispatch stored before it
 *   hands it on.
 * - `deliver`: everything else, on the path it takes in every other session: a daemon's message,
 *   any GitHub event, Envoy's own notices, any Slack post, and any agent's message or Dispatch
 *   event, whether or not it names the controller.
 */
export type ControllerInbound = { readonly kind: "person" } | { readonly kind: "deliver" };

/**
 * Whether `topic` is a GitHub branch push subject,
 * `notifications.github.<owner>.<repo>.push.branch.<branch>` (`githubSubject` with kind
 * `push.branch.<branch>`): owner, repository and branch are one segment each, since the listener
 * writes a dot in any of them as `_`. A tag push (`push.tag.<tag>`) and a repository-level
 * `push` are not. A controller keeps such a topic across a resume.
 */
export function branchPushSubject(topic: string): boolean {
  if (!topic.startsWith(GITHUB_TOPIC_PREFIX)) return false;
  const rest = topic.slice(GITHUB_TOPIC_PREFIX.length).split(".");
  return rest.length === 5 && rest[2] === "push" && rest[3] === "branch" && rest[4] !== "";
}

/** What `rendered`, one inbound event delivered to a Legion controller, is to that session. */
export function controllerInbound(rendered: RenderInboundResult): ControllerInbound {
  const actor = rendered.dispatchActor;
  return rendered.envelope?.source === "dispatch" &&
    actor?.kind === "user" &&
    actor.act === undefined
    ? { kind: "person" }
    : { kind: "deliver" };
}
