import { expect, test } from "bun:test";
import { projectInScope } from "../../../skills/owner-proxy/scripts/kinds/github/projects.ts";
import {
  type GitHubRead,
  githubPages,
  githubRequest,
} from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const repo = "example/managed";
const path = `/repos/${repo}/pulls?state=open`;
const config = {} as ProxyConfig;

test("the owner identity check blocks an item request made under a different login", async () => {
  const paths: string[] = [];
  const read: typeof fetch = Object.assign(
    async (input: string | URL | Request) => {
      paths.push(new URL(String(input)).pathname);
      return Response.json({ login: "other" });
    },
    { preconnect: fetch.preconnect }
  );
  await expect(githubRequest("owner", "fixture", path, undefined, read)).rejects.toThrow(
    "owner mismatch"
  );
  expect(paths).toEqual(["/user"]);
});

test("the authenticated owner can list open pull requests", async () => {
  const seen: [string, string | null][] = [];
  const read: typeof fetch = Object.assign(
    async (input: string | URL | Request, init?: RequestInit) => {
      const route = new URL(String(input)).pathname;
      seen.push([route, new Headers(init?.headers).get("Authorization")]);
      return route === "/user"
        ? Response.json({ login: "Owner" })
        : Response.json([{ number: 23 }]);
    },
    { preconnect: fetch.preconnect }
  );
  const result = await githubRequest("owner", "fixture", path, undefined, read);
  expect(await result.json()).toEqual([{ number: 23 }]);
  expect(seen).toEqual([
    ["/user", "Bearer fixture"],
    [`/repos/${repo}/pulls`, "Bearer fixture"],
  ]);
});

test("a signed Actions artifact download does not receive the GitHub bearer", async () => {
  const seen: [string, string | null][] = [];
  const read: typeof fetch = Object.assign(
    async (input: string | URL | Request, init?: RequestInit) => {
      const target = new URL(String(input));
      seen.push([target.hostname, new Headers(init?.headers).get("Authorization")]);
      if (target.pathname === "/user") return Response.json({ login: "Owner" });
      if (target.hostname === "api.github.com") {
        return new Response(null, {
          status: 302,
          headers: {
            location: "https://results.actions.githubusercontent.com/artifact.zip?sig=fixture",
          },
        });
      }
      return new Response("fixture zip");
    },
    { preconnect: fetch.preconnect }
  );
  const response = await githubRequest(
    "owner",
    "fixture",
    `/repos/${repo}/actions/artifacts/7/zip`,
    undefined,
    read
  );
  expect(await response.text()).toBe("fixture zip");
  expect(seen).toEqual([
    ["api.github.com", "Bearer fixture"],
    ["api.github.com", "Bearer fixture"],
    ["results.actions.githubusercontent.com", null],
  ]);
});

test("a Link header adds the next page without widening which repositories are read", async () => {
  const paths: string[] = [];
  const read: GitHubRead = async (_config, _repository, page) => {
    paths.push(page);
    if (paths.length === 1)
      return Response.json([{ number: 23 }], {
        headers: {
          Link: '<https://api.github.com/repositories/999/pulls?state=closed&page=2>; rel="next"',
        },
      });
    return Response.json([{ number: 85 }]);
  };
  const pages = await Array.fromAsync(githubPages(read, config, repo, path));
  expect(pages).toEqual([[{ number: 23 }], [{ number: 85 }]]);
  expect(paths).toEqual([path, `${path}&page=2`]);
});

test("an error on a later page refuses rather than returning a partial queue", async () => {
  const read: GitHubRead = async (_config, _repository, page) =>
    page.includes("page=2")
      ? Response.json({ message: "Forbidden" }, { status: 403 })
      : Response.json([{ number: 23 }], {
          headers: { Link: `<https://api.github.com${path}&page=2>; rel="next"` },
        });
  await expect(Array.fromAsync(githubPages(read, config, repo, path))).rejects.toThrow("403");
});

test("live scope selects the mapped repo and excludes disabled and unmapped repos", () => {
  const projects = new Map([
    [repo, "WORK"],
    ["example/other", "COLD"],
  ]);
  const mode = () => "shadow" as const;
  const allowed = { config, projects: ["WORK"], mode };
  expect(projectInScope(allowed, projects, repo)).toEqual({ project: "WORK", mode: "shadow" });
  expect(projectInScope(allowed, projects, "example/other")).toBeUndefined();
  expect(projectInScope(allowed, projects, "example/unmapped")).toBeUndefined();
  const excluded = { config, excludeProjects: ["WORK"], mode };
  expect(projectInScope(excluded, projects, repo)).toBeUndefined();
  expect(projectInScope(excluded, projects, "example/other")).toEqual({
    project: "COLD",
    mode: "shadow",
  });
});

test("a shared repository with an off project never enters the GitHub scope", () => {
  const projects = new Map([[repo, ["LIVE", "DISABLED"]]]);
  const mode = (project?: string) => (project === "DISABLED" ? "off" : "shadow");
  expect(projectInScope({ config, mode }, projects, repo)).toBeUndefined();
  expect(projectInScope({ config, mode, projects: ["LIVE"] }, projects, repo)).toBeUndefined();
});
