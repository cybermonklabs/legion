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

/** What `rendered`, one inbound event delivered to a Legion controller, is to that session. */
export function controllerInbound(rendered: RenderInboundResult): ControllerInbound {
  const actor = rendered.dispatchActor;
  return rendered.envelope?.source === "dispatch" &&
    actor?.kind === "user" &&
    actor.act === undefined
    ? { kind: "person" }
    : { kind: "deliver" };
}
