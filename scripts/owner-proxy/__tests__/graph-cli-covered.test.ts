import { expect, test } from "bun:test";
import type { GhGet } from "../../../skills/owner-proxy/scripts/kinds/graph-items/coverage.ts";
import { cli, fakeCtx } from "./fixtures/graph-cli.ts";

const FIXED = "01930000-0000-7000-8000-000000000001";

function github(pull: unknown, reviewers: unknown, status = 200): GhGet {
  return async (path) => {
    if (path.endsWith("/requested_reviewers")) return { status, body: reviewers };
    return { status: 200, body: pull };
  };
}

function askRow(id: string, question: string): unknown {
  return {
    id,
    question,
    waiting_on_person: "ada@example.org",
    created_at: "2026-12-10T00:00:00Z",
    owner: { issue: { key: "ACME-5" } },
  };
}

test("covered answers the review request that covers a pull request", async () => {
  const ctx = fakeCtx({});
  ctx.deps.gh = github({ state: "open" }, { users: [{ login: "Ada" }], teams: [] });
  const r = await cli(["covered", "--pr", "acme/app#1"], ctx);
  expect(r).toMatchObject({
    code: 0,
    json: { covered: true, mode: "shadow", reason: "review requested of ada", ask: null },
  });
});

test("covered names the open ask that covers the pull request", async () => {
  const ctx = fakeCtx({});
  ctx.deps.gh = github({ state: "closed", merged: true }, { users: [], teams: [] });
  ctx.deps.dispatchGet = async () => ({
    status: 200,
    body: { asks: [askRow(FIXED, "Review acme/app#1?")] },
  });
  const r = await cli(["covered", "--pr", "acme/app#1"], ctx);
  expect(r.code).toBe(0);
  expect(r.json).toMatchObject({ covered: false });
  expect(r.json.ask).toEqual({ id: FIXED, ref: `dispatch://ACME-5/ask/${FIXED}` });
});

test("a read it cannot make is unknown, never not covered", async () => {
  const ctx = fakeCtx({});
  ctx.deps.gh = github({ state: "open" }, {}, 502);
  const r = await cli(["covered", "--pr", "acme/app#1"], ctx);
  expect(r).toMatchObject({ code: 6, json: { result: "unknown" } });
  expect(r.json.covered).toBeUndefined();
});

test("covered refuses a pull request it cannot name", async () => {
  expect(await cli(["covered", "--pr", "acme/app"], fakeCtx({}))).toMatchObject({ code: 2 });
});
