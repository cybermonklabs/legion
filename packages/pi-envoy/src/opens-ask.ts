import { asObject } from "@legion/envoy-client/dispatch-commands/context";

function adviceCount(details: unknown, key: "decision_blocks" | "decision_blocks_added"): number {
  const count = asObject(asObject(details)?.advice)?.[key];
  return typeof count === "number" ? count : 0;
}

export function opensAsk({
  toolName,
  details,
}: {
  readonly toolName: string;
  readonly details: unknown;
}): boolean {
  switch (toolName) {
    case "dispatch_ask":
      return asObject(details)?.not_asked !== true;
    case "dispatch_request_approval":
      return true;
    case "dispatch_issue":
    case "dispatch_artifact":
      return adviceCount(details, "decision_blocks") > 0;
    case "dispatch_doc_edit":
      return adviceCount(details, "decision_blocks_added") > 0;
    default:
      return false;
  }
}
