import { followReport } from "../kinds/follow/report.ts";
import type { ProxyEntry } from "./entry.ts";

export function followSummary(
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  link: (label: string, ref: string) => string
) {
  const { stalled, elapsed } = followReport(records, from.toISOString(), to.toISOString());
  return [
    ...stalled.map(
      ({ item, cause }) =>
        `- Stalled twice: ${link(item, item)}. ${link(cause.reason.replaceAll("_", " "), cause.evidence)}.`
    ),
    ...elapsed.map(({ item, step, duration_ms, duration_bounds_ms, evidence }) => {
      const minutes = duration_bounds_ms
        ? `${Math.floor(duration_bounds_ms.lower / 6_000) / 10}–${Math.ceil(duration_bounds_ms.upper / 6_000) / 10}`
        : String(Math.round(duration_ms / 6_000) / 10);
      return `- ${link(item, item)} reached ${step.replaceAll("_", " ")} after ${minutes} minutes. ${link("Evidence", evidence)}.`;
    }),
  ];
}
