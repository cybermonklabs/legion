import { afterEach, expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { readGitHubArchitecture } from "../../../skills/owner-proxy/scripts/kinds/github/architecture.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import readerTools from "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts";
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const repository = "example/remote";
const revision = "a".repeat(40);
const date = "2026-01-02T03:04:00Z";
const root = "## Design principles\n- Record using the supported interface.\n";
const component = "## Design principles\n- Keep store writes atomic.\n";

test("facts bind the remote root and changed component architecture to the judged revision", async () => {
  const paths: string[] = [];
  const read: GitHubRead = recordGitHubRead(async (_config, scope, path) => {
    expect(scope).toBe(repository);
    paths.push(path);
    if (path.endsWith(`/git/commits/${revision}`)) {
      return Response.json({ sha: revision, committer: { date } });
    }
    if (path.endsWith(`/contents/ARCHITECTURE.md?ref=${revision}`)) return new Response(root);
    if (path.endsWith(`/contents/store/ARCHITECTURE.md?ref=${revision}`))
      return new Response(component);
    return new Response(null, { status: 404 });
  });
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

// Not parallel: the decision reader loads its private directory and cutoff from the process environment.
test("Decision Support reads the bound architecture from its private packet with no repository checkout", async () => {
  const directory = await mkdtemp(join(tmpdir(), "github-architecture-reader-"));
  const path = "store/ARCHITECTURE.md";
  const link = `https://github.com/${repository}/blob/${revision}/${path}`;
  const record = { repository, path, revision, date, text: component, link };
  const environment = {
    OWNER_PROXY_JUDGE_DIRECTORY: directory,
    OWNER_PROXY_READER_CUT: date,
    OWNER_PROXY_READER_CHECKOUT: directory,
    OWNER_PROXY_READER_OWNER: "owner@example.test",
  };
  const previous = Object.fromEntries(
    Object.keys(environment).map((key) => [key, process.env[key]])
  );
  try {
    await writeFile(join(directory, "architecture.json"), JSON.stringify([record]), {
      mode: 0o600,
    });
    Object.assign(process.env, environment);
    const registered = new Map<
      string,
      Parameters<Parameters<typeof readerTools>[0]["registerTool"]>[0]["execute"]
    >();
    readerTools({
      on() {},
      registerTool(tool) {
        registered.set(tool.name, tool.execute);
      },
    });
    const tool = registered.get("decision_architecture");
    if (!tool) throw new Error("Decision Support did not register its architecture reader");
    const result = await tool("fixture", { repository, path });
    expect(JSON.parse(result.content[0]?.text ?? "null")).toEqual(record);
    await expect(
      tool("wrong-repository", { repository: "example/unrelated", path })
    ).rejects.toThrow();
  } finally {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    await rm(directory, { recursive: true });
  }
});
