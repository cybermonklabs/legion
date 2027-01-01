import type { ProxyConfig } from "../../lib/config.ts";
import { type GitHubRead, githubReadError, githubResponsePath } from "../github/transport.ts";

function codeownersPattern(pattern: string): RegExp | undefined {
  if (!pattern || /^(?:!|\\#)|[[\]]/.test(pattern)) return undefined;
  const directory = pattern.endsWith("/");
  const path = pattern.replace(/^\//, "").replace(/\/$/, "");
  if (!path) return undefined;
  const rooted = pattern.startsWith("/") || path.includes("/");
  const wildcard = path.replace(/\\ |\*\*\/|\*\*|\*|\?|[\\^$+?.()|{}]/g, (token) => {
    switch (token) {
      case "\\ ":
        return " ";
      case "**/":
        return "(?:[^/]+/)*";
      case "**":
        return ".*";
      case "*":
        return "[^/]*";
      case "?":
        return "[^/]";
      default:
        return `\\${token}`;
    }
  });
  return new RegExp(
    `${rooted ? "^" : "(?:^|/)"}${wildcard}${directory ? "/" : rooted ? "$" : "(?:$|/)"}`
  );
}

export async function readCodeowners(
  read: GitHubRead,
  config: ProxyConfig,
  repository: string,
  base: string
) {
  const identities = new Set(
    [
      `@${config.owner.github}`,
      config.owner.email,
      ...config.github.teams.map((team) => `@${team}`),
    ].map((identity) => identity.toLowerCase())
  );
  const rules: { pattern: RegExp; owned: boolean }[] = [];
  for (const path of [".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"]) {
    const route = `/repos/${repository}/contents/${path}?ref=${base}`;
    const response = await read(config, repository, route, "application/vnd.github.raw+json");
    if (response.status === 404) continue;
    const actual = githubResponsePath(response) ?? route;
    if (!response.ok) throw githubReadError(actual, `CODEOWNERS returned HTTP ${response.status}`);
    try {
      const content = new TextDecoder("utf-8", { fatal: true }).decode(
        await response.arrayBuffer()
      );
      if (Buffer.byteLength(content) > 3 * 1024 * 1024)
        throw new Error("The base CODEOWNERS exceeds GitHub's size limit");
      for (const line of content.split(/\r?\n/)) {
        const [glob, ...owners] =
          (line.split("#", 1)[0]?.trim() ?? "").match(/(?:\\ |[^\s])+/g) ?? [];
        if (glob === undefined || line.trimStart().startsWith("\\#")) continue;
        const pattern = codeownersPattern(glob);
        if (
          pattern &&
          owners.every((owner) => /^(?:@[\w.-]+(?:\/[\w.-]+)?|[^@\s]+@[^@\s]+)$/.test(owner))
        ) {
          rules.push({
            pattern,
            owned: owners.some((owner) => identities.has(owner.toLowerCase())),
          });
        }
      }
    } catch (error) {
      throw githubReadError(actual, error);
    }
    return {
      link: `https://github.com/${repository}/blob/${base}/${path}`,
      owns: (filename: string) =>
        rules.findLast(({ pattern }) => pattern.test(filename))?.owned === true,
    };
  }
  return { link: undefined, owns: () => false };
}
