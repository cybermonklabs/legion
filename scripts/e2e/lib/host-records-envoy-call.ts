import type { Json } from "./host-records-runtime";

export function envoyCall(asked: string | undefined, name: string): { tool: string; args: Json } {
  if (asked === "ROLE") return { tool: "envoy_role_set", args: { role: name } };
  if (asked === "TELL") {
    const [role, message] = name.split(".");
    return { tool: "envoy_publish", args: { topic: `notifications.role.${role}`, message } };
  }
  if (asked === "SEND") {
    const [session_id, message] = name.split(".");
    return { tool: "envoy_send", args: { session_id, message } };
  }
  return {
    tool: asked === "UNFOLLOW" ? "envoy_unsubscribe" : "envoy_subscribe",
    args: { topics: [name] },
  };
}
