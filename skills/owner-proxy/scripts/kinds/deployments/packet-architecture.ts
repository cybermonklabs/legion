import type { ProxyConfig } from "../../lib/config.ts";
import { readGitHubArchitecture } from "../github/architecture.ts";
import type { GitHubRead } from "../github/transport.ts";
import { unreadable } from "./candidate-gate.ts";

export async function readDeploymentArchitecture(
  read: GitHubRead,
  config: ProxyConfig,
  repository: string,
  revision: string,
  paths: string[],
  failures: string[]
) {
  const readDocument: GitHubRead = async (...args) => {
    const [, , path, accept] = args;
    if (accept !== "application/vnd.github.raw+json") return read(...args);
    try {
      const response = await read(...args);
      if (response.status === 404) return response;
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const text = new TextDecoder("utf-8", { fatal: true }).decode(await response.arrayBuffer());
      return new Response(text);
    } catch (error) {
      failures.push(unreadable(path, error));
      return new Response(null, { status: 404 });
    }
  };
  try {
    return await readGitHubArchitecture(readDocument, config, repository, revision, paths);
  } catch (error) {
    failures.push(unreadable("architecture revision", error));
    return [];
  }
}
