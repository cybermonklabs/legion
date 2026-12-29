import { credentialEnv } from "./act-request.ts";
import { githubRepository } from "./act-state.ts";
import { captureCommand } from "./commands.ts";
import { credentialFor, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";

export function writeCredential(config: ProxyConfig, entry: ProxyEntry) {
  const repo = githubRepository(entry);
  const service = repo ? "github" : "dispatch";
  const org = repo?.split("/", 1)[0]?.toLowerCase();
  const keys = config.credentials.github;
  const key =
    org && typeof keys === "object"
      ? Object.keys(keys).find((name) => name.toLowerCase() === org)
      : org;
  return { service, name: credentialFor(config, service, "write", key) } as const;
}

export function brokerCommand(name: string, grant: string, args: string[]) {
  const env = { ...process.env };
  delete env[credentialEnv];
  return captureCommand(
    [
      "agent-secrets",
      "--grant",
      grant,
      `${name}=${credentialEnv}`,
      "--reason",
      "Apply one recorded verdict for the owner.",
      "--",
      process.execPath,
      new URL("./act-send.ts", import.meta.url).pathname,
      ...args,
    ],
    { timeoutMs: 240_000, env }
  );
}

export function writeGrant(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  name: string
): string {
  const start = records.findLast((row) => row.type === "start");
  const status = records.findLast(
    (row) =>
      row.type === "grant_status" &&
      row.start_id === start?.id &&
      row.config_at === config.changed_at
  );
  const expiry = field(status?.write_grant_expiries, name);
  if (expiry !== null && !(typeof expiry === "string" && Date.parse(expiry) > Date.now()))
    return "";
  return stringField(status?.write_grants, name);
}
