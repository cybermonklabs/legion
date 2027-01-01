import { isDeepStrictEqual } from "node:util";
import { asObject, stringField } from "./json.ts";
import type { WakeFields } from "./wake-state.ts";

export function deploymentDependency(
  entry: WakeFields,
  records: readonly WakeFields[]
): "ready" | "waiting" | "blocked" {
  if (entry.kind !== "deployments" || entry.depends_on === undefined) return "ready";
  const dependency = asObject(entry.depends_on);
  const item = stringField(dependency, "item");
  if (!item || dependency?.revision === undefined) return "blocked";
  const latest = records.findLast(
    (record) =>
      record.kind === "deployments" &&
      record.item === item &&
      [
        "found",
        "verdict",
        "confirmed",
        "cancelled",
        "stale_caught",
        "unknown",
        "owner_answer",
      ].includes(record.type)
  );
  if (!latest) return "waiting";
  if (!isDeepStrictEqual(latest.revision, dependency.revision)) return "blocked";
  if (latest.type === "found") return "waiting";
  if (latest.type === "confirmed") {
    return latest.action === "approve" &&
      latest.judge_session &&
      latest.token_id &&
      latest.source_id
      ? "ready"
      : "blocked";
  }
  if (
    latest.type === "verdict" &&
    latest.action === "approve" &&
    latest.verdict === "act" &&
    latest.mode === "decide" &&
    latest.sample === false
  )
    return "waiting";
  return "blocked";
}
