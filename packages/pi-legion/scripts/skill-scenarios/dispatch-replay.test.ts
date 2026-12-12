import { afterEach, expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { dispatchReplayStandIn, stillAbsent } from "./dispatch-replay";

const fresh = temporaryDirectories("skill-dispatch-replay");
const servers: Server<undefined>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const at = "2026-01-01T00:00:00Z";
const asOf = `as_of=${encodeURIComponent(at)}`;
const issue = { key: "DEMO-21", title: "Plan DEMO-21", referenced_by_count: 7, children: [] };
const missing = { error: "issue DEMO-9 not found", code: "ISSUE_NOT_FOUND" };

/** A stand-in of three captured reads (an issue, a missing issue's 404, the issue's comments)
 *  whose served Dispatch reads `referenced_by_count` or not (`issueReadCounts`), its read log's
 *  directory, and a GET of it that gives the status, the cut header and the JSON body. */
async function standIn(issueReadCounts: boolean) {
  const directory = fresh();
  const json = (route: string, status: number, body: unknown) => ({
    path: route,
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  });
  const server = await dispatchReplayStandIn(directory, {
    reads: [
      json("/api/v1/issues/DEMO-21", 200, issue),
      json("/api/v1/issues/DEMO-9", 404, missing),
      json("/api/v1/issues/DEMO-21/comments", 200, []),
    ],
    withheld: [],
    at,
    session: "ses-owner",
    issueReadCounts,
    onFault(fault) {
      throw new Error(fault.fault);
    },
  });
  servers.push(server);
  const get = async (route: string) => {
    const answer = await fetch(new URL(route, server.url));
    return {
      status: answer.status,
      cut: answer.headers.get(DISPATCH_AS_OF_HEADER),
      body: (await answer.json()) as unknown,
    };
  };
  const logged = async () =>
    (await readFile(path.join(directory, "dispatch-reads.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { path: string; status: number; captured: boolean })
      .map(({ path: route, status, captured }) => [route, status, captured]);
  return { get, logged };
}

const INVALID_VALUES = ["all", "", "none&referenced_by_count=none"];

// Catches a stand-in that answers the dispatch CLI's issue read (DispatchClient.getIssue sends
// referenced_by_count=none) as not captured, so every `dispatch read`, `doc-read` and
// `issue-update` of a replayed turn fails, or that answers it as a Dispatch that reads the member
// does where the served one, older than issueReadCountsBacklinks, ignores it: a null count, or a
// refusal of a value that Dispatch never read. The row below is its control.
test("where the served Dispatch ignores referenced_by_count, the stand-in answers an issue read that names it as the captured read, whatever its value", async () => {
  const { get, logged } = await standIn(false);
  const captured = { status: 200, cut: at, body: issue };
  expect(await get(`/api/v1/issues/DEMO-21?referenced_by_count=none&${asOf}`)).toEqual(captured);
  for (const value of INVALID_VALUES)
    expect(await get(`/api/v1/issues/DEMO-21?referenced_by_count=${value}&${asOf}`)).toEqual(
      captured
    );
  expect(await get("/api/v1/issues/DEMO-9?referenced_by_count=none")).toEqual({
    status: 404,
    cut: null,
    body: missing,
  });
  expect(await get("/api/v1/issues/DEMO-21/comments?referenced_by_count=none")).toMatchObject({
    status: 404,
    body: { code: "REBUILD_NOT_CAPTURED" },
  });
  expect((await logged())[0]).toEqual([
    `/api/v1/issues/DEMO-21?referenced_by_count=none&${asOf}`,
    200,
    true,
  ]);
});

// Catches a stand-in that answers the CLI's issue read as not captured, or, where the served
// Dispatch declares issueReadCountsBacklinks, with the captured count rather than null, or takes a
// value that Dispatch refuses 400 INVALID_QUERY. The row above is its control.
test("where the served Dispatch reads referenced_by_count, the stand-in answers none with a null count and refuses any other value 400 INVALID_QUERY", async () => {
  const { get, logged } = await standIn(true);
  const uncounted = { ...issue, referenced_by_count: null };
  expect(await get(`/api/v1/issues/DEMO-21?referenced_by_count=none&${asOf}`)).toEqual({
    status: 200,
    cut: at,
    body: uncounted,
  });
  expect(await get("/api/v1/issues/DEMO-21?referenced_by_count=none")).toEqual({
    status: 200,
    cut: null,
    body: uncounted,
  });
  expect(await get(`/api/v1/issues/DEMO-21?${asOf}`)).toEqual({
    status: 200,
    cut: at,
    body: issue,
  });
  expect(await get("/api/v1/issues/DEMO-9?referenced_by_count=none")).toEqual({
    status: 404,
    cut: null,
    body: missing,
  });
  for (const value of INVALID_VALUES)
    expect(await get(`/api/v1/issues/DEMO-21?referenced_by_count=${value}`)).toEqual({
      status: 400,
      cut: null,
      body: { error: "referenced_by_count must be given once, as none", code: "INVALID_QUERY" },
    });
  expect(await get("/api/v1/issues/DEMO-21/comments?referenced_by_count=none")).toMatchObject({
    status: 404,
    body: { code: "REBUILD_NOT_CAPTURED" },
  });
  expect((await logged()).slice(0, 2)).toEqual([
    [`/api/v1/issues/DEMO-21?referenced_by_count=none&${asOf}`, 200, true],
    ["/api/v1/issues/DEMO-21?referenced_by_count=none", 200, true],
  ]);
});

// Catches a run-served answer that keeps naming an indexed member absent after the run's writes
// give it, drops one an indexed element still lacks, keeps one whose parent is gone, or misreads
// an escaped pointer segment.
test("an indexed absent pointer is dropped once the served body holds its member, and another stays", () => {
  const body = JSON.stringify({
    artifacts: [{ id: "art-1", kind: "doc" }, { id: "art-2" }],
    "a/b": {},
    "c~d": { role: "plan" },
  });
  const indexed = "/artifacts/0/kind, /artifacts/1/kind, /artifacts/2/kind";
  expect(stillAbsent(indexed, body)).toBe("/artifacts/1/kind");
  expect(stillAbsent("/a~1b/role,/c~0d/role", body)).toBe("/a~1b/role");
  expect(stillAbsent("/artifacts/0/kind", body)).toBeUndefined();
  expect(stillAbsent("/artifacts/1/kind", "not JSON")).toBeUndefined();
});

// Catches an array-wide absent pointer dropped while one element still lacks its member, kept
// after every element gives it, or a captured value rewritten when every pointer still holds.
test("a star absent pointer stays while any element lacks its member and drops once none does", () => {
  const captured = " /artifacts/*/kind , /route_status";
  const lacking = JSON.stringify({ artifacts: [{ kind: "doc" }, {}] });
  const giving = JSON.stringify({ artifacts: [{ kind: "doc" }, { kind: "file" }] });
  expect(stillAbsent(captured, lacking)).toBe(captured);
  expect(stillAbsent(captured, giving)).toBe("/route_status");
  const given = JSON.stringify({ artifacts: [], route_status: null });
  expect(stillAbsent(captured, given)).toBeUndefined();
});
