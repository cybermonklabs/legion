import type { ProxyConfig } from "./config.ts";
import { cliDispatchListGet, type DispatchListGet } from "./dispatch-list-transport.ts";
import { field } from "./json.ts";

export async function readProjectRepositories(
  get: DispatchListGet = cliDispatchListGet({ timeoutMs: 30_000 })
): Promise<Record<string, string>> {
  const repositories: [string, string][] = [];
  const visited = new Set<string>();
  let path = "/api/v2/projects?limit=200";
  for (;;) {
    visited.add(path);
    const { body } = await get(path);
    const rows = field(body, "items");
    const total = field(body, "total");
    const next = field(body, "next");
    if (
      !Array.isArray(rows) ||
      typeof total !== "number" ||
      !Number.isSafeInteger(total) ||
      total < 0 ||
      next === undefined
    )
      throw new Error("Dispatch answered without a complete list of project repositories");
    for (const row of rows) {
      const key = field(row, "key");
      const repo = field(row, "default_repository");
      if (typeof key === "string" && typeof repo === "string") repositories.push([key, repo]);
    }
    if (next === null) return Object.fromEntries(repositories);
    if (
      typeof next !== "string" ||
      !next.startsWith("/api/v2/projects?") ||
      next.includes("#") ||
      visited.has(next)
    )
      throw new Error("Invalid Dispatch project continuation");
    path = next;
  }
}

export async function readGrantProjectRepositories(config: ProxyConfig) {
  const needsProjectRepositories =
    config.credentials.github &&
    Object.values(config.projects).some(
      ({ kinds }) => kinds?.code_owner_reviews !== undefined || kinds?.deployments !== undefined
    );
  return needsProjectRepositories ? await readProjectRepositories() : {};
}
