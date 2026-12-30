import { captureCommand } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { field } from "./json.ts";

export async function readProjectRepositories(): Promise<Record<string, string>> {
  const result = await captureCommand(["dispatch", "api", "--path", "/api/v1/projects"], {
    timeoutMs: 30_000,
  });
  if (result.code !== 0)
    throw new Error(`Could not read project repositories: ${result.stderr.trim()}`);
  const rows: unknown = JSON.parse(result.stdout);
  if (!Array.isArray(rows))
    throw new Error("Dispatch answered without a list of project repositories");
  return Object.fromEntries(
    rows.flatMap((row: unknown) => {
      const key = field(row, "key");
      const repo = field(row, "default_repo");
      return typeof key === "string" && typeof repo === "string" ? [[key, repo]] : [];
    })
  );
}

export async function readGrantProjectRepositories(config: ProxyConfig) {
  const needsProjectRepositories =
    config.credentials.github &&
    Object.values(config.projects).some(
      ({ kinds }) => kinds?.code_owner_reviews !== undefined || kinds?.deployments !== undefined
    );
  return needsProjectRepositories ? await readProjectRepositories() : {};
}
