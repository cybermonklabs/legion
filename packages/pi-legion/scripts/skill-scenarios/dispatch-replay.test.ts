import { afterEach, expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { dispatchReplayStandIn } from "./dispatch-replay";

const fresh = temporaryDirectories("skill-dispatch-replay");
const servers: Server<undefined>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const at = "2026-01-01T00:00:00Z";
const asOf = `as_of=${encodeURIComponent(at)}`;
const issue = { key: "DEMO-21", title: "Plan DEMO-21", referenced_by_count: 7, children: [] };
const missing = { error: "issue DEMO-9 not found", code: "ISSUE_NOT_FOUND" };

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
