import type { ProxyEntry } from "./entry.ts";
import { asObject, stringField } from "./json.ts";
import { githubItemRepository, githubRepo } from "./learning-github-api.ts";

export function principleRepositories(records: readonly ProxyEntry[], asOf = Infinity) {
  const latest = new Map<string, ProxyEntry>();
  const destinations = new Map<string, Record<string, unknown>>();
  for (const entry of records) {
    if (
      (entry.type === "principle_target" || entry.type === "principle_update") &&
      typeof entry.principle_id === "string" &&
      Date.parse(entry.at) <= asOf
    ) {
      latest.set(entry.principle_id, entry);
      const target = asObject(entry.target) ?? asObject(asObject(entry.receipt)?.destination);
      if (target) destinations.set(entry.principle_id, target);
    }
  }
  return (line: ProxyEntry): string | null | undefined => {
    const record = latest.get(line.id);
    const target =
      destinations.get(line.id) ?? asObject(line.target) ?? asObject(line.intended_target);
    if (target?.kind === "github")
      return githubRepo(stringField(target, "repo"))?.toLowerCase() ?? null;
    if (target?.kind === "document" || target?.kind === "file" || target?.kind === "report")
      return undefined;
    if (line.destination === "github" || record?.destination === "github") {
      const repo = githubItemRepository(record?.link) ?? githubItemRepository(line.answer_link);
      return repo?.toLowerCase() ?? null;
    }
    if (line.destination === "file" && record?.destination !== "file") return null;
  };
}

export function activePrincipleLines(records: readonly ProxyEntry[], asOf = Infinity) {
  const visible = records.filter(
    (entry) => Date.parse(entry.at) <= asOf && entry.verification !== "unverified"
  );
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
