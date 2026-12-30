import { expect, spyOn } from "bun:test";
import { rm } from "node:fs/promises";
import { join } from "node:path";
import { prepareReviewPackets } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/packets.ts";
import { verdictFor } from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

type Fault = "failure" | "malformed" | "slow";
const repo = "example/managed";
const root = `/repos/${repo}`;
const head = "a".repeat(40);
const base = "b".repeat(40);
const work: WorkItem = {
  kind: "code_owner_reviews",
  item: `https://github.com/${repo}/pull/23`,
  project: "TEST",
  mode: "shadow",
  entry_id: "entry",
  reason: "new",
  revision: head,
  arrived: "2026-12-01T00:19:00Z",
  free_at: null,
};
const config = {
  owner: { github: "reviewer", email: "reviewer@example.com" },
  github: { orgs: ["example"], teams: [] },
} as unknown as ProxyConfig;
const pull = {
  number: 23,
  html_url: work.item,
  state: "open",
  head: { sha: head },
  base: { sha: base },
  user: { login: "author" },
  changed_files: 1,
  additions: 1,
  deletions: 0,
};
const comparison = {
  base_commit: { sha: base },
  files: [
    {
      filename: "src/app.ts",
      status: "added",
      additions: 1,
      deletions: 0,
      changes: 1,
      patch: "@@ -0,0 +1 @@\n+export const ready = true;",
    },
  ],
};
const comments = ["/issues/23/comments", "/pulls/23/reviews", "/pulls/23/comments"];
const ownerFiles = [".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"];
const pullPath = `${root}/pulls/23`;
const endpointCases = [
  { name: "initial review packet pull request", path: pullPath, binding: 1 },
  { name: "final review packet pull request", path: pullPath, binding: 2 },
  { name: "review packet comparison", path: `${root}/compare/${base}...${head}`, missing: /diff/ },
  ...ownerFiles.map((file) => ({
    name: `review packet ${file}`,
    path: `${root}/contents/${file}`,
    ownerFile: file,
    missing: /CODEOWNERS/,
  })),
  ...["ARCHITECTURE.md", "src/ARCHITECTURE.md"].map((file) => ({
    name: `review packet ${file}`,
    path: `${root}/contents/${file}`,
    missing: /principles/,
  })),
  {
    name: "review packet architecture revision",
    path: `${root}/git/commits/${base}`,
    missing: /principles/,
  },
  ...comments.map((path) => ({
    name: `review discussion ${path}`,
    path: `${root}${path}`,
    discussion: true,
    missing: /discussion/,
  })),
];

export const reviewPacketReadCases = endpointCases.map((route) => ({
  name: route.name,
  async check(fault: Fault) {
    let elapsed = 0;
    let bindings = 0;
    let reached = 0;
    const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
    const read: GitHubRead = async (_config, _owner, path) => {
      const request = new URL(path, "https://api.github.com");
      const where = request.pathname;
      if (where === pullPath) bindings += 1;
      const injected =
        where === route.path && (!("binding" in route) || bindings === route.binding);
      if (injected) {
        reached += 1;
        if (fault === "failure") return new Response(null, { status: 503 });
        if (fault === "slow" && !("discussion" in route))
          throw new Error("GitHub owner read timed out");
        if (fault === "malformed") {
          if (where.includes("/contents/")) return new Response(Uint8Array.of(255));
          const row =
            where === `${root}/pulls/23/comments`
              ? { id: 1, body: 5, user: { login: "reviewer" } }
              : null;
          return Response.json("discussion" in route ? [row] : row);
        }
        elapsed += 43_000;
      }
      if (where === pullPath) return Response.json(pull);
      if (where.includes("/compare/")) return Response.json(comparison);
      if (ownerFiles.some((name) => where === `${root}/contents/${name}`))
        return where.endsWith(`contents/${"ownerFile" in route ? route.ownerFile : ownerFiles[0]}`)
          ? new Response("* @reviewer\n")
          : new Response(null, { status: 404 });
      if (where.endsWith("/ARCHITECTURE.md")) return new Response("# Working principles\n");
      if (where.includes("/git/commits/"))
        return Response.json({ sha: base, committer: { date: "2026-12-01T00:17:00Z" } });
      if (comments.some((endpoint) => where === `${root}${endpoint}`)) {
        const number = Number(request.searchParams.get("page") ?? 1);
        const continued = injected && number < 6;
        request.searchParams.set("page", String(number + 1));
        return Response.json(
          [{ id: number, body: `Evidence from ${where}`, user: { login: "reviewer" } }],
          {
            headers: continued ? { link: `<${request.href}>; rel="next"` } : undefined,
          }
        );
      }
      throw new Error(`Unexpected GitHub request ${path}`);
    };
    let directory: string | undefined;
    try {
      const prepare = () => prepareReviewPackets(work, config, { read });
      if ("binding" in route) {
        await expect(prepare()).rejects.toThrow();
      } else {
        directory = await prepare();
        const { facts } = await Bun.file(join(directory, "facts.json")).json();
        if (fault === "slow" && "discussion" in route) {
          expect(facts.cannotRead).toBeUndefined();
          expect(reached).toBe(6);
          expect(facts.evidence).toContainEqual(
            expect.objectContaining({ text: `Evidence from ${route.path}` })
          );
        } else {
          expect(facts.cannotRead).toMatch(route.missing);
          const verdict = verdictFor(
            work.kind,
            facts,
            { verdict: "act", action: "approve", act_text: "Approve", evidence: [] },
            []
          );
          expect(verdict.verdict).toBe("cannot_judge");
          if ("discussion" in route) {
            const sibling = comments.find((path) => `${root}${path}` !== route.path);
            expect(facts.evidence).toContainEqual(
              expect.objectContaining({ text: `Evidence from ${root}${sibling}` })
            );
          }
        }
      }
      expect(reached).toBeGreaterThan(0);
    } finally {
      clock.mockRestore();
      if (directory) await rm(directory, { recursive: true });
    }
  },
}));
