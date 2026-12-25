import type { RenderInboundResult } from "@legion/envoy-client/delivery";

export type ControllerInbound = { readonly kind: "person" } | { readonly kind: "deliver" };

export function controllerInbound(rendered: RenderInboundResult): ControllerInbound {
  const actor = rendered.dispatchActor;
  return rendered.envelope?.source === "dispatch" &&
    actor?.kind === "user" &&
    actor.act === undefined
    ? { kind: "person" }
    : { kind: "deliver" };
}
