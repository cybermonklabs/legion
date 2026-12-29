import type { ProxyEntry } from "./entry.ts";

export function activePrincipleLines(records: readonly ProxyEntry[], asOf = Infinity) {
  const visible = records.filter((entry) => Date.parse(entry.at) <= asOf);
  const retired = new Set(
    visible.flatMap((entry) => {
      if (entry.type === "principle_retired") return [entry.principle_id ?? entry.line_id];
      if (entry.type === "principle_line" && typeof entry.replaces === "string") {
        return [entry.replaces];
      }
      return [];
    })
  );
  return visible.filter((entry) => entry.type === "principle_line" && !retired.has(entry.id));
}
