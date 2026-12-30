import { join } from "node:path";
import type { ProxyConfig } from "../../lib/config.ts";
import { utcTime } from "../../lib/entry.ts";
import { field, stringField } from "../../lib/json.ts";
import type { GitHubRead } from "./transport.ts";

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
    const response = await read(
      config,
      repository,
      `${base}/contents/${encoded}?ref=${revision}`,
      "application/vnd.github.raw+json"
    );
    if (response.status === 404) continue;
    if (!response.ok) throw new Error(`GitHub ${path} returned HTTP ${response.status}`);
    fetched.push({
      repository,
      path,
      revision,
      link: `https://github.com/${repository}/blob/${revision}/${encoded}`,
      text: new TextDecoder("utf-8", { fatal: true }).decode(await response.arrayBuffer()),
    });
  }
  if (!fetched.length) return [];
  const metadata = await read(config, repository, `${base}/git/commits/${revision}`);
  if (!metadata.ok)
    throw new Error(`GitHub architecture revision returned HTTP ${metadata.status}`);
  const commit: unknown = await metadata.json();
  if (stringField(commit, "sha") !== revision)
    throw new Error("GitHub returned a different architecture revision");
  const date = utcTime(field(field(commit, "committer"), "date"), "architecture revision date");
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
