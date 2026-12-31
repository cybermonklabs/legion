import type { Json } from "./host-records-runtime";

export function envoyCall(asked: string | undefined, name: string): { tool: string; args: Json } {
  if (asked === "ROLE") return { tool: "envoy_role_set", args: { role: name } };
  return {
    tool: asked === "UNFOLLOW" ? "envoy_unsubscribe" : "envoy_subscribe",
    args: { topics: [name] },
  };
}
