import { expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  assertGitHubWireRequests,
  canonicalGitHubWireRoute,
  recordGitHubRead,
  summarizeGitHubWire,
  verifyGitHubFaultCoverage,
} from "./github-wire-fixture.ts";

const config = {} as ProxyConfig;

test("an unknown emitted route fails the fixture even if a caller catches the read error", async () => {
  const sentinel = "/repos/example/managed/owner-proxy-wire-sentinel?per_page=100";
  const read = recordGitHubRead(async () => Response.json([]));
  await expect(read(config, "example/managed", sentinel)).rejects.toThrow(sentinel);
  expect(assertGitHubWireRequests).toThrow(sentinel);
});

test("an unknown query on a known endpoint fails the exact wire guard", async () => {
  const sentinel = "/repos/example/managed/pulls?state=open&owner_proxy_wire_sentinel=1";
  const read = recordGitHubRead(async () => Response.json([]));
  await expect(read(config, "example/managed", sentinel)).rejects.toThrow(sentinel);
  expect(assertGitHubWireRequests).toThrow(sentinel);
});

test("an empty trace cannot verify GitHub endpoint coverage", () => {
  expect(() => summarizeGitHubWire([])).toThrow(/no GitHub requests/i);
});

test("emitting a known route does not satisfy its fault coverage", () => {
  const url = "/repos/example/managed/pulls/1";
  const observed = summarizeGitHubWire([{ url }, { url, fault: "503" }, { url, fault: "cutoff" }]);
  expect(() => verifyGitHubFaultCoverage(observed)).toThrow(
    "/repos/{org}/{repo}/pulls/{number} is missing malformed"
  );
  const covered = summarizeGitHubWire([
    { url },
    { url, fault: "503" },
    { url, fault: "cutoff" },
    { url, fault: "malformed" },
  ]);
  expect(() => verifyGitHubFaultCoverage(covered)).not.toThrow();
});

test("a fault marker without its matching request cannot satisfy the wire inventory", () => {
  expect(() =>
    summarizeGitHubWire([
      { url: "/repos/example/managed/pulls/1" },
      { url: "/repos/example/managed/pulls/2", fault: "malformed" },
    ])
  ).toThrow(/no matching emitted URL/);
});

test("GitHub wire normalization preserves query structure and pagination", () => {
  const branch = "/repos/example/managed/branches/release%2Fnext";
  expect(canonicalGitHubWireRoute(branch)).toBe("/repos/{org}/{repo}/branches/{branch}");
  const search = (query: string, params = "per_page=100") =>
    `/search/issues?${new URLSearchParams({ q: query })}&${params}`;
  const direct = canonicalGitHubWireRoute(
    search("is:pr is:open repo:owner/repo review-requested:someone")
  );
  expect(direct).toBe(
    canonicalGitHubWireRoute(search("is:pr is:open repo:elsewhere/another review-requested:other"))
  );
  expect(direct).not.toBe(
    canonicalGitHubWireRoute(
      search("is:pr is:open repo:owner/repo team-review-requested:owner/team")
    )
  );
  expect(direct).not.toBe(
    canonicalGitHubWireRoute(
      search("is:pr is:open org:owner -repo:owner/repo review-requested:someone")
    )
  );
  expect(direct).not.toBe(
    canonicalGitHubWireRoute(
      search("is:pr is:open repo:owner/repo review-requested:someone", "page=2&per_page=100")
    )
  );
  expect(direct).not.toBe(
    canonicalGitHubWireRoute(
      search("is:pr is:open repo:owner/repo review-requested:someone", "per_page=30")
    )
  );
});

test("explicit page 1 cannot masquerade as page 2", () => {
  const query = "/repos/example/managed/actions/runs/42/approvals?per_page=100";
  expect(canonicalGitHubWireRoute(`${query}&page=1`)).not.toBe(
    canonicalGitHubWireRoute(`${query}&page=2`)
  );
  expect(canonicalGitHubWireRoute(`${query}&page=2`)).toBe(
    canonicalGitHubWireRoute(`${query}&page=3`)
  );
});

const coveredRequest = (url: string) =>
  [{ url }, { url, fault: "503" }, { url, fault: "malformed" }, { url, fault: "cutoff" }] as const;

test("page 2 requires its own GitHub faults", () => {
  const first = "/repos/example/managed/actions/runs/42/approvals?per_page=100";
  const later = `${first}&page=2`;
  const shape = "/repos/{org}/{repo}/actions/runs/{id}/approvals?page=%7Bpage%7D&per_page=100";
  expect(() =>
    verifyGitHubFaultCoverage(summarizeGitHubWire([...coveredRequest(first), { url: later }]))
  ).toThrow(`${shape} is missing cutoff`);
  expect(() =>
    verifyGitHubFaultCoverage(
      summarizeGitHubWire([...coveredRequest(first), ...coveredRequest(later)])
    )
  ).not.toThrow();
});

test("an omitted page 2 request fails the required inventory check", () => {
  const first = "/repos/example/managed/actions/runs/42/approvals?per_page=100";
  const later = `${first}&page=2`;
  const expected = [
    "/repos/{org}/{repo}/actions/runs/{id}/approvals?per_page=100",
    "/repos/{org}/{repo}/actions/runs/{id}/approvals?page=%7Bpage%7D&per_page=100",
  ];
  expect(() =>
    verifyGitHubFaultCoverage(summarizeGitHubWire([...coveredRequest(first)]), expected)
  ).toThrow(`Missing emitted GitHub wire query ${expected[1]}`);
  expect(() =>
    verifyGitHubFaultCoverage(
      summarizeGitHubWire([...coveredRequest(first), ...coveredRequest(later)]),
      expected
    )
  ).not.toThrow();
});

test("open pulls require their own GitHub cutoff", () => {
  const search =
    "/search/issues?per_page=100&q=is%3Apr+is%3Aopen+repo%3Aexample%2Fmanaged+review-requested%3Aoctocat";
  const open = "/repos/example/managed/pulls?state=open";
  const table = summarizeGitHubWire([
    ...coveredRequest(search),
    { url: open },
    { url: open, fault: "503" },
    { url: open, fault: "malformed" },
  ]);
  expect(() => verifyGitHubFaultCoverage(table)).toThrow(
    "/repos/{org}/{repo}/pulls?state=open is missing cutoff"
  );
  expect(() =>
    verifyGitHubFaultCoverage(
      summarizeGitHubWire([...coveredRequest(search), ...coveredRequest(open)])
    )
  ).not.toThrow();
});
