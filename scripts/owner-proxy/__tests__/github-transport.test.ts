import { afterEach, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  boundedPreviewArchive,
  decodePreviewArchive,
} from "../../../skills/owner-proxy/scripts/kinds/deployments/preview-archive.ts";
import { projectInScope } from "../../../skills/owner-proxy/scripts/kinds/github/projects.ts";
import {
  type GitHubRead,
  githubPage,
  githubPages,
  githubRequest,
  readAsGitHubOwner,
} from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  assertGitHubWireRequests,
  canonicalGitHubWireRoute,
  emitGitHubWireEvidence,
  recordGitHubFault,
  recordGitHubFetch,
  recordGitHubRead,
} from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const repo = "example/managed";
const path = `/repos/${repo}/pulls?state=open`;
const config = {} as ProxyConfig;
const transportDirectories = temporaryDirectories("github-transport");

test("the owner identity check blocks an item request made under a different login", async () => {
  const paths: string[] = [];
  const read: typeof fetch = recordGitHubFetch(
    Object.assign(
      async (input: string | URL | Request) => {
        paths.push(new URL(String(input)).pathname);
        return Response.json({ login: "other" });
      },
      { preconnect: fetch.preconnect }
    )
  );
  await expect(githubRequest("owner", "fixture", path, undefined, read)).rejects.toThrow(
    "owner mismatch"
  );
  expect(paths).toEqual(["/user"]);
});

test.each(["HTTP 503", "malformed login"])(
  "an identity read with %s blocks the item request",
  async (fault) => {
    const paths: string[] = [];
    const request = recordGitHubFetch(
      Object.assign(
        async (input: string | URL | Request) => {
          const target = new URL(String(input));
          paths.push(target.pathname);
          if (fault === "HTTP 503") return new Response(null, { status: 503 });
          recordGitHubFault(target.href, "malformed");
          return Response.json({ login: null });
        },
        { preconnect: fetch.preconnect }
      )
    );
    await expect(githubRequest("owner", "fixture", path, undefined, request)).rejects.toThrow(
      fault === "HTTP 503" ? "/user: identity read returned HTTP 503" : "/user: owner mismatch"
    );
    expect(paths).toEqual(["/user"]);
  }
);

test("the authenticated owner can list open pull requests", async () => {
  const seen: [string, string | null][] = [];
  const read: typeof fetch = recordGitHubFetch(
    Object.assign(
      async (input: string | URL | Request, init?: RequestInit) => {
        const route = new URL(String(input)).pathname;
        seen.push([route, new Headers(init?.headers).get("Authorization")]);
        return route === "/user"
          ? Response.json({ login: "Owner" })
          : Response.json([{ number: 23 }]);
      },
      { preconnect: fetch.preconnect }
    )
  );
  const result = await githubRequest("owner", "fixture", path, undefined, read);
  expect(await result.json()).toEqual([{ number: 23 }]);
  expect(seen).toEqual([
    ["/user", "Bearer fixture"],
    [`/repos/${repo}/pulls`, "Bearer fixture"],
  ]);
});

test("the GitHub transport child preserves the target response Date", async () => {
  const directory = transportDirectories();
  writeFileSync(
    join(directory, "agent-secrets"),
    `#!/bin/sh
[ "$1" = FIXTURE_GITHUB=OWNER_PROXY_GITHUB_READ_TOKEN ] || exit 91
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$#" -eq 6 ] || exit 92
shift
case "$2" in */kinds/github/transport.ts) ;; *) exit 93 ;; esac
OWNER_PROXY_GITHUB_READ_TOKEN=fixture exec "$1" --preload "$GITHUB_DATE_FETCH_FIXTURE" "$2" "$3" "$4" "$5"
`,
    { mode: 0o700 }
  );
  const restore = captureEnvironment(["PATH", "GITHUB_DATE_FETCH_FIXTURE"]);
  try {
    process.env.PATH = directory;
    process.env.GITHUB_DATE_FETCH_FIXTURE = join(import.meta.dir, "github-date-fetch.fixture.ts");
    const page = await githubPage(
      readAsGitHubOwner,
      {
        ...config,
        owner: { email: "owner@example.com", github: "owner" },
        credentials: { github: "FIXTURE_GITHUB", grant_ttl: 60_000 },
      },
      repo,
      path
    );
    expect(page.body).toEqual([{ number: 23 }]);
    expect(page.next).toBe("2");
    expect(page.date).toBe("Wed, 07 Jan 2026 12:00:00 GMT");
  } finally {
    restore();
  }
});

test("a signed Actions artifact download does not receive the GitHub bearer", async () => {
  const seen: [string, string | null][] = [];
  const read: typeof fetch = recordGitHubFetch(
    Object.assign(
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
    )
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

test.each(["HTTP 503", "malformed ZIP"])(
  "a signed artifact download exposes %s to the packet reader",
  async (fault) => {
    const download = "https://results.actions.githubusercontent.com/artifact.zip?sig=fixture";
    const request = recordGitHubFetch(
      Object.assign(
        async (input: string | URL | Request, init?: RequestInit) => {
          const target = new URL(String(input));
          if (target.pathname === "/user") return Response.json({ login: "owner" });
          if (target.origin === "https://api.github.com")
            return new Response(null, { status: 302, headers: { location: download } });
          expect(new Headers(init?.headers).has("Authorization")).toBe(false);
          if (fault === "HTTP 503") return new Response(null, { status: 503 });
          recordGitHubFault(target.href, "malformed");
          return new Response(Uint8Array.of(0xff));
        },
        { preconnect: fetch.preconnect }
      )
    );
    const endpoints: string[] = [];
    const response = await githubRequest(
      "owner",
      "fixture",
      `/repos/${repo}/actions/artifacts/7/zip`,
      undefined,
      request,
      (endpoint) => endpoints.push(endpoint)
    );
    expect(endpoints).toEqual([
      "/user",
      `/repos/${repo}/actions/artifacts/7/zip`,
      "https://results.actions.githubusercontent.com/artifact.zip",
    ]);
    if (fault === "HTTP 503") expect(response.status).toBe(503);
    else {
      const bytes = await boundedPreviewArchive(response);
      expect(() => decodePreviewArchive(bytes)).toThrow(/ZIP/);
    }
  }
);

test("a Link header adds the next page without widening which repositories are read", async () => {
  const paths: string[] = [];
  const read: GitHubRead = recordGitHubRead(async (_config, _repository, page) => {
    paths.push(page);
    if (paths.length === 1)
      return Response.json([{ number: 23 }], {
        headers: {
          Link: '<https://api.github.com/repositories/999/pulls?state=closed&page=2>; rel="next"',
        },
      });
    return Response.json([{ number: 85 }]);
  });
  const pages = await Array.fromAsync(githubPages(read, config, repo, path));
  expect(pages).toEqual([[{ number: 23 }], [{ number: 85 }]]);
  expect(paths).toEqual([path, `${path}&page=2`]);
});

test("an error on a later page refuses rather than returning a partial queue", async () => {
  const read: GitHubRead = recordGitHubRead(async (_config, _repository, page) =>
    page.includes("page=2")
      ? Response.json({ message: "Forbidden" }, { status: 403 })
      : Response.json([{ number: 23 }], {
          headers: { Link: `<https://api.github.com${path}&page=2>; rel="next"` },
        })
  );
  await expect(Array.fromAsync(githubPages(read, config, repo, path))).rejects.toThrow("403");
});

test("open-pull pagination surfaces a 503 after yielding the readable first page", async () => {
  const read = recordGitHubRead(async (_config, _repository, request) =>
    request.includes("page=2")
      ? new Response(null, { status: 503 })
      : Response.json([{ number: 23 }], {
          headers: { Link: `<https://api.github.com${path}&page=2>; rel="next"` },
        })
  );
  const pages = githubPages(read, config, repo, path);
  expect(await pages.next()).toEqual({ value: [{ number: 23 }], done: false });
  await expect(pages.next()).rejects.toThrow("HTTP 503");
});

test("open-pull pagination preserves an unchecked row and its readable sibling for the decoder", async () => {
  const read = recordGitHubRead(async (_config, _repository, request) => {
    recordGitHubFault(request, "malformed");
    return Response.json([null, { number: 23 }]);
  });
  expect(await Array.fromAsync(githubPages(read, config, repo, path))).toEqual([
    [null, { number: 23 }],
  ]);
});

for (const target of [path, `${path}&page=2`]) {
  for (const fault of ["503", "malformed", "cutoff"] as const) {
    test(`open pulls ${target === path ? "first" : "subsequent"} page has its own ${fault} control`, async () => {
      const later = `${path}&page=2`;
      const requested: string[] = [];
      const deadline = new AbortController();
      let acceptedAbort = false;
      let interrupted = true;
      const read = recordGitHubRead(async (_config, _repo, request) => {
        requested.push(request);
        const row = { number: request === path ? 23 : 85 };
        const headers =
          request === path ? { Link: `<https://api.github.com${later}>; rel="next"` } : undefined;
        if (interrupted && request === target) {
          if (fault === "503") return new Response(null, { status: 503 });
          if (fault === "malformed") {
            recordGitHubFault(request, "malformed");
            return Response.json([null, row], { headers });
          }
          // Keep the target read in flight until its own deadline aborts it.
          const { promise, reject } = Promise.withResolvers<never>();
          deadline.signal.addEventListener(
            "abort",
            () => {
              acceptedAbort = true;
              recordGitHubFault(request, "cutoff");
              reject(deadline.signal.reason);
            },
            { once: true }
          );
          setTimeout(
            () => deadline.abort(new DOMException("Open pull page deadline", "TimeoutError")),
            10
          );
          await promise;
        }
        return Response.json([row], { headers });
      });
      const pages = githubPages(read, config, repo, path);
      if (target === later) {
        expect(await pages.next()).toEqual({ done: false, value: [{ number: 23 }] });
      }
      if (fault === "malformed") {
        expect(await pages.next()).toEqual({
          done: false,
          value: [null, { number: target === path ? 23 : 85 }],
        });
      } else {
        await expect(pages.next()).rejects.toThrow(
          fault === "503" ? "HTTP 503" : "Open pull page deadline"
        );
      }
      expect(requested.at(-1)).toBe(target);
      expect(acceptedAbort).toBe(fault === "cutoff");
      interrupted = false;
      expect(await Array.fromAsync(githubPages(read, config, repo, path))).toEqual([
        [{ number: 23 }],
        [{ number: 85 }],
      ]);
      emitGitHubWireEvidence({
        shape: canonicalGitHubWireRoute(target),
        path: "transport",
        fault,
        outcome: "observed",
        url: target,
        abortedInFlight: acceptedAbort,
        recoveredUrls: requested.slice(-2),
      });
    });
  }
}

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
