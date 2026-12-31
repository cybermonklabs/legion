import { expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  assertGitHubWireRequests,
  canonicalGitHubWireRoute,
  githubFailureRead,
  namesGitHubFailureRead,
  recordGitHubRead,
  summarizeGitHubWire,
  verifyGitHubFaultCoverage,
  verifyGitHubMatrixEvidence,
  verifyGitHubWireFiles,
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

test("a later-page shape cannot borrow faults from another exact page", () => {
  const first = "/repos/example/managed/actions/runs/42/approvals?per_page=100";
  const page2 = `${first}&page=2`;
  const page3 = `${first}&page=3`;
  const table = summarizeGitHubWire([
    { url: page2 },
    { url: page2, fault: "503" },
    { url: page2, fault: "malformed" },
    { url: page3 },
    { url: page3, fault: "cutoff" },
  ]);
  expect(() => verifyGitHubFaultCoverage(table)).toThrow("has no exact URL with all three faults");
  expect(() =>
    verifyGitHubFaultCoverage(summarizeGitHubWire([...coveredRequest(page2), { url: page3 }]))
  ).not.toThrow();
});

test("failure receipts must identify the full API page or the signed origin and path", () => {
  const first = "/repos/example/managed/actions/runs/42/approvals?per_page=100";
  const second = `${first}&page=2`;
  const signed = "https://results.actions.githubusercontent.com/artifact.zip?sig=synthetic";
  const read = githubFailureRead(signed);
  expect(namesGitHubFailureRead(`GitHub ${second}: deadline reached`, first)).toBe(false);
  expect(namesGitHubFailureRead(`GitHub ${first}: deadline reached`, second)).toBe(false);
  expect(namesGitHubFailureRead(`GitHub ${second}: deadline reached`, second)).toBe(true);
  expect(namesGitHubFailureRead(`GitHub packet read deadline at ${second}. Next attempt.`, second))
    .toBe(true);
  expect(
    namesGitHubFailureRead("GitHub /repos/example/managed/pulls/42: owner mismatch", "/user")
  ).toBe(false);
  expect(namesGitHubFailureRead("GitHub /user: owner mismatch", "/user")).toBe(true);
  expect(read).toBe("https://results.actions.githubusercontent.com/artifact.zip");
  expect(namesGitHubFailureRead(`GitHub ${signed}: deadline reached`, signed)).toBe(false);
  expect(namesGitHubFailureRead(`GitHub ${read}: deadline reached`, signed)).toBe(true);
});

test("named and periodic coverage each require the same failed route, item and receipt", () => {
  const url = "https://api.github.com/repos/example/managed/issues/24/events?per_page=100&page=2";
  const shape = "/repos/{org}/{repo}/issues/{number}/events?page=%7Bpage%7D&per_page=100";
  const item = "https://github.com/example/managed/pull/24";
  const sibling = "https://github.com/example/other/pull/23";
  const table = summarizeGitHubWire([...coveredRequest(url)]);
  const rows = ["named", "periodic"].flatMap((path) =>
    (["503", "malformed", "cutoff"] as const).map((fault) => ({
      shape,
      path,
      stage: "discovery",
      fault,
      outcome: "observed",
      item,
      sibling,
      failureScope: "item",
      beganPending: fault === "cutoff",
      originWake: { run: 1, path },
      first: { run: 1 },
      faultRequest: {
        url,
        command: "wake" as const,
        method: "GET",
        fault,
        run: 1,
        outcome: fault === "cutoff" ? "cancelled" : "responded",
        status: fault === "503" ? 503 : 200,
      },
      receipt: {
        id: "receipt",
        key: "delivery-key",
        confirmation: "report-confirmation",
        failureRow: "report-member",
        episodeKey: "episode-key",
        command: "wake" as const,
        read: "/repos/example/managed/issues/24/events?per_page=100&page=2",
        failureItem: item,
        run: 1,
      },
      next: {
        run: 2,
        item: { item },
        recoveredRead: {
          url,
          command: "wake" as const,
          method: "GET",
          run: 2,
          outcome: "responded",
          status: 200,
        },
      },
      unaffectedWork: { item: sibling, arrived: "2026-12-01T00:19:00Z" },
    }))
  );
  const cutoff = rows[2];
  expect(() =>
    verifyGitHubMatrixEvidence(
      rows.filter(({ path }) => path === "periodic"),
      table,
      [shape]
    )
  ).toThrow("named cutoff");
  for (const wrong of [
    { ...cutoff, originWake: { ...cutoff.originWake, path: "periodic" } },
    { ...cutoff, receipt: { ...cutoff.receipt, failureItem: sibling } },
    { ...cutoff, receipt: { ...cutoff.receipt, read: cutoff.receipt.read.replace("&page=2", "") } },
    {
      ...cutoff,
      next: {
        ...cutoff.next,
        recoveredRead: { ...cutoff.next.recoveredRead, url: url.replace("&page=2", "") },
      },
    },
  ]) {
    expect(() =>
      verifyGitHubMatrixEvidence(
        rows.map((row) => (row === cutoff ? wrong : row)),
        table,
        [shape]
      )
    ).toThrow("named cutoff");
  }
  expect(() => verifyGitHubMatrixEvidence(rows, table, [shape])).not.toThrow();
});

const tracePath = process.env.OWNER_PROXY_GITHUB_WIRE_TRACE;
const evidencePath = process.env.OWNER_PROXY_GITHUB_WIRE_MATRIX_EVIDENCE;
if (evidencePath) {
  test("verify saved GitHub wire matrix evidence", () => {
    if (!tracePath) throw new Error("The saved matrix verifier requires the matching request trace");
    verifyGitHubWireFiles(tracePath, evidencePath);
  });
}
