import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import { utcTime } from "../../lib/entry.ts";
import { field, stringField } from "../../lib/json.ts";
import { decodeGitHubBody, githubAnsweredWithoutFact, githubJson } from "./request.ts";
import { type GitHubRead, githubReadError, githubResponsePath } from "./transport.ts";

export interface ArchitectureAtRevision {
  repository: string;
  path: string;
  revision: string;
  date: string;
  link: string;
  text: string;
}

export async function readGitHubArchitecture(
  read: GitHubRead,
  config: ProxyConfig,
  repository: string,
  revision: string,
  changedFiles: readonly string[]
): Promise<ArchitectureAtRevision[]> {
  const documents = ["ARCHITECTURE.md"];
  const seen = new Set<string>();
  for (const file of changedFiles) {
    const parts = file.split("/").slice(0, -1);
    if (parts.some((part) => !part || part === "." || part === "..")) continue;
    let directory = "";
    for (const part of parts) {
      directory += `${part}/`;
      if (!seen.has(directory)) documents.push(`${directory}ARCHITECTURE.md`);
      seen.add(directory);
    }
  }
  const fetched = [];
  const base = `/repos/${repository}`;
  for (const path of documents) {
    const encoded = path.split("/").map(encodeURIComponent).join("/");
    const route = `${base}/contents/${encoded}?ref=${revision}`;
    const response = await read(config, repository, route, "application/vnd.github.raw+json");
    if (response.status === 404) continue;
    const actual = githubResponsePath(response) ?? route;
    if (!response.ok)
      throw githubReadError(actual, `architecture document returned HTTP ${response.status}`);
    let text: string;
    try {
      text = await decodeGitHubBody(response, async () =>
        new TextDecoder("utf-8", { fatal: true }).decode(await response.arrayBuffer())
      );
    } catch (error) {
      throw githubReadError(actual, error);
    }
    fetched.push({
      repository,
      path,
      revision,
      link: `https://github.com/${repository}/blob/${revision}/${encoded}`,
      text,
    });
  }
  if (!fetched.length) return [];
  const route = `${base}/git/commits/${revision}`;
  const metadata = await read(config, repository, route);
  const actual = githubResponsePath(metadata) ?? route;
  if (!metadata.ok)
    throw githubReadError(actual, `architecture revision returned HTTP ${metadata.status}`);
  const commit = await githubJson(metadata, actual, "architecture revision reply is not JSON");
  if (stringField(commit, "sha") !== revision)
    await githubAnsweredWithoutFact(metadata, actual, "returned a different architecture revision");
  let date: string;
  try {
    date = utcTime(field(field(commit, "committer"), "date"), "architecture revision date");
  } catch (error) {
    return githubAnsweredWithoutFact(metadata, actual, error);
  }
  return fetched.map((document) => ({ ...document, date }));
}

export async function packetArchitecture(directory: string, repository: string, path: string) {
  const packet = Bun.file(join(directory, "architecture.json"));
  if (!(await packet.exists())) return undefined;
  const documents: ArchitectureAtRevision[] = await packet.json();
  return documents.find(
    (document) =>
      document.repository.toLowerCase() === repository.toLowerCase() && document.path === path
  );
}
