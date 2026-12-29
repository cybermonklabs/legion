import { expect, test } from "bun:test";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const repository = "example/remote";
const revision = "a".repeat(40);
const date = "2026-01-02T03:04:00Z";
const root = "## Design principles\n- Record using the supported interface.\n";
const component = "## Design principles\n- Keep store writes atomic.\n";

test("facts bind the remote root and changed component architecture to the judged revision", async () => {
  const { readGitHubArchitecture } = await import(
    "../../../skills/owner-proxy/scripts/kinds/github/architecture.ts"
  );
  const paths: string[] = [];
  const read: GitHubRead = async (_config, scope, path) => {
    expect(scope).toBe(repository);
    paths.push(path);
    if (path.endsWith(`/git/commits/${revision}`)) {
      return Response.json({ sha: revision, committer: { date } });
    }
    if (path.endsWith(`/contents/ARCHITECTURE.md?ref=${revision}`)) return new Response(root);
    if (path.endsWith(`/contents/store/ARCHITECTURE.md?ref=${revision}`))
      return new Response(component);
    return new Response(null, { status: 404 });
  };
  const records = await readGitHubArchitecture(read, {} as ProxyConfig, repository, revision, [
    "store/config.ts",
    "store/table.ts",
  ]);
  expect(paths).toEqual([
    `/repos/${repository}/contents/ARCHITECTURE.md?ref=${revision}`,
    `/repos/${repository}/contents/store/ARCHITECTURE.md?ref=${revision}`,
    `/repos/${repository}/git/commits/${revision}`,
  ]);
  expect(records).toEqual([
    {
      repository,
      path: "ARCHITECTURE.md",
      revision,
      date,
      text: root,
      link: `https://github.com/${repository}/blob/${revision}/ARCHITECTURE.md`,
    },
    {
      repository,
      path: "store/ARCHITECTURE.md",
      revision,
      date,
      text: component,
      link: `https://github.com/${repository}/blob/${revision}/store/ARCHITECTURE.md`,
    },
  ]);
});
