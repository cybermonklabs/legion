import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { RunCtx } from "../../owner-proxy/graph/ctx.ts";
import type { RecordVersion } from "../../owner-proxy/graph/outcome.ts";
import type { DispatchGet } from "../../owner-proxy/graph/source.ts";
import { buildPacket, packetViolations } from "../backtest-packet.ts";
import {
  CLOSED_V2,
  CUT,
  ctxStub,
  dispatchGetStub,
  EVENT,
  LATER,
  OPEN_V1,
  packetDeps,
  recordText,
  resolved,
  T0,
} from "./agreement-fixtures.ts";

const directories = temporaryDirectories("backtest-packet");

function headers(text: string): string[] {
  return text.split("\n").filter((line) => /^\[\d{4}-/.test(line));
}

test("buildPacket keeps only messages dated at or before the cut", async () => {
  const root = directories("packets");
  const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), { root, cut: true });

  expect(packet.excluded).toBeNull();
  expect(readFileSync(join(packet.dir, "record.md"), "utf8")).toBe(OPEN_V1.text);
  expect(headers(readFileSync(join(packet.dir, "thread-0.md"), "utf8"))).toHaveLength(2);
  expect(await packetViolations(packet.dir, CUT)).toEqual({ later: [], undated: [] });
});

test("a packet built without the cut is named by packetViolations", async () => {
  // Read as Dispatch stands now, the asks list also holds an ask made after the cut.
  const dispatchGet: DispatchGet = async (path) =>
    path === "/api/v1/asks/open?project=ACME"
      ? {
          status: 200,
          body: {
            asks: [
              {
                id: "a1",
                owner: { issue: { key: "ACME-9" } },
                waiting_on_person: "ada@example.org",
                question: "Does Ada renew the acme contract?",
                created_at: LATER,
              },
            ],
          },
        }
      : dispatchGetStub(path);
  const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps({ dispatchGet }), {
    root: directories("packets"),
    cut: false,
  });

  expect(headers(readFileSync(join(packet.dir, "thread-0.md"), "utf8"))).toHaveLength(3);
  const { later, undated } = await packetViolations(packet.dir, CUT);
  expect(later).toEqual([
    "asks-open.json: an ask made at 2026-11-11T00:00:00Z, after the cut",
    "github-acme-graph-4.json: the merged event of 2026-11-11T06:00:00Z, after the cut",
    "github-acme-graph-4.json: the closed event of 2026-11-11T06:00:00Z, after the cut",
    "thread-0.md: a message of 2026-11-11T00:00:00+00:00 by Grace Hopper, after the cut",
  ]);
  // A read made as of no time holds no date, so it is undated, never later.
  expect(undated).toEqual([
    "asks-open.json: read as of no time, so the asks open now",
    "dispatch-ACME-3.md: read as of no time, so as Dispatch stands now",
  ]);
});

test("a thread whose text no message header dates is refused, since it cannot be held to the cut", async () => {
  // A source ctx renders as text with no `[time] author` header, such as a document.
  const undated: RunCtx = async (args, options) =>
    args.includes("--thread") && args.at(-1) === "slack:C1/1"
      ? resolved("The renewal was signed on 2026-11-11, after the cut.")
      : ctxStub(args, options);
  const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps({ ctx: undated }), {
    root: directories("packets"),
    cut: true,
  });
  expect((await packetViolations(packet.dir, CUT)).undated).toContain(
    "thread-0.md: text with no dated message header, so it cannot be held to the cut"
  );
  // Control: the same packet with every thread dated at or before the cut has no violation.
  const dated = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), {
    root: directories("packets"),
    cut: true,
  });
  expect(await packetViolations(dated.dir, CUT)).toEqual({ later: [], undated: [] });
});

test("the GitHub state is replayed to the cut", async () => {
  const at = (cut: boolean) =>
    buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps(), { root: directories("packets"), cut });
  const read = (dir: string) =>
    JSON.parse(readFileSync(join(dir, "github-acme-graph-4.json"), "utf8"));

  expect(read((await at(true)).dir)).toMatchObject({
    state: "open",
    merged: false,
    requested_reviewers: ["ada"],
  });
  expect(read((await at(false)).dir)).toMatchObject({ state: "closed", merged: true });
});

test("the packet's work item gives the owner role only for the owner's name", async () => {
  const owned: RecordVersion = {
    ...OPEN_V1,
    text: OPEN_V1.text.replace("owner: unassigned", 'owner: "Ada Lovelace"'),
  };
  expect(owned.text).not.toBe(OPEN_V1.text);
  const roles = async (version: RecordVersion) => {
    const packet = await buildPacket(EVENT, [version], packetDeps(), {
      root: directories("packets"),
      cut: true,
    });
    return JSON.parse(readFileSync(join(packet.dir, "work-item.json"), "utf8")).roles;
  };

  expect(await roles(OPEN_V1)).toEqual(["waiting_on"]);
  expect(await roles(owned)).toEqual(["owner", "waiting_on"]);
});

test("the packet status has the live packet's shape: what was skipped and what it holds in part", async () => {
  const pointers = Array.from({ length: 13 }, (_, i) => `slack:C9/${i}`);
  const many: RecordVersion = {
    ...OPEN_V1,
    text: recordText({ status: "open", sources: pointers }),
  };
  const ctx: RunCtx = async (args) =>
    resolved(`[2026-11-10T01:00:00+00:00] Grace Hopper [top-level]\nAbout ${args.at(-1)}`);
  const packet = await buildPacket(EVENT, [many], packetDeps({ ctx }), {
    root: directories("packets"),
    cut: true,
  });

  const status = JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8"));
  expect(Object.keys(status).sort()).toEqual(["cut", "skipped"]);
  // The title names acme/graph#4, whose coverage and ARCHITECTURE.md the backtest does not read.
  expect(status.skipped.map((s: string) => s.slice(0, s.indexOf(":")))).toEqual([
    "coverage of acme/graph#4",
    "ARCHITECTURE.md of acme/graph",
  ]);
  expect(status.cut).toEqual(["cited threads: 13 named, the first 12 read"]);
});

test("the work item names the owner, the owner's always_ask list and the item's project", async () => {
  const packet = await buildPacket(
    EVENT,
    [OPEN_V1, CLOSED_V2],
    packetDeps({
      projects: new Set(["ACME", "GRAPH"]),
      repoProjects: new Map([["acme/graph", "GRAPH"]]),
    }),
    { root: directories("packets"), cut: true }
  );
  expect(JSON.parse(readFileSync(join(packet.dir, "work-item.json"), "utf8"))).toMatchObject({
    item: "questions/a.md",
    records_project: "ACME",
    owner: { person: "Ada Lovelace", email: "ada@example.org", github: "ada" },
    item_project: "GRAPH",
    always_ask: ["a change of a permission boundary"],
  });
});

test("the open asks are those that wait on the owner, in each project the item touches, as of the cut", async () => {
  const asked: URLSearchParams[] = [];
  const dispatchGet: DispatchGet = async (path) => {
    if (!path.startsWith("/api/v1/asks/open?")) return dispatchGetStub(path);
    const query = new URLSearchParams(path.split("?")[1]);
    asked.push(query);
    const project = query.get("project");
    const ask = (who: string, email: string) => ({
      id: `${project}-${who}`,
      owner: { issue: { key: `${project}-1` } },
      waiting_on_person: email,
      question: `Does ${who} renew the acme contract?`,
      created_at: T0,
    });
    return {
      status: 200,
      body: {
        as_of: query.get("as_of"),
        asks: [ask("ada", "ada@example.org"), ask("grace", "grace@example.org")],
      },
    };
  };
  const packet = await buildPacket(
    EVENT,
    [OPEN_V1, CLOSED_V2],
    packetDeps({
      dispatchGet,
      projects: new Set(["ACME", "GRAPH"]),
      repoProjects: new Map([["acme/graph", "GRAPH"]]),
    }),
    { root: directories("packets"), cut: true }
  );
  const open = JSON.parse(readFileSync(join(packet.dir, "asks-open.json"), "utf8"));
  expect(open.asks.map((a: { ref: string }) => a.ref)).toEqual([
    "dispatch://ACME-1/ask/ACME-ada",
    "dispatch://GRAPH-1/ask/GRAPH-ada",
  ]);
  expect(asked.map((q) => [q.get("project"), q.get("as_of")])).toEqual([
    ["ACME", CUT],
    ["GRAPH", CUT],
  ]);
  expect(await packetViolations(packet.dir, CUT)).toEqual({ later: [], undated: [] });
});

test("the packet status names each part the backtest cannot hold to the cut", async () => {
  const ASK_ID = "0193aaaa-0000-7000-8000-000000000001";
  const citing: RecordVersion = {
    ...OPEN_V1,
    text: recordText({
      status: "open",
      sources: ["slack:C1/1"],
      tracked_by: ["https://github.com/acme/graph/pull/4"],
      body: `Asked in dispatch://ACME-3/ask/${ASK_ID}.`,
    }),
  };
  const packet = await buildPacket(EVENT, [citing], packetDeps(), {
    root: directories("packets"),
    cut: true,
  });
  const status = JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8"));
  expect(status.skipped.map((s: string) => s.slice(0, s.indexOf(":")))).toEqual([
    `ask ${ASK_ID}`,
    "coverage of acme/graph#4",
    "ARCHITECTURE.md of acme/graph",
  ]);
});

test("a cited thread with no message at or before the cut is named in the packet status", async () => {
  const later: RunCtx = async (args, options) =>
    args.includes("--thread") && args.at(-1) === "slack:C1/1"
      ? resolved("[2026-11-11T00:00:00+00:00] Grace Hopper [top-level]\nMerged it myself, done.")
      : ctxStub(args, options);
  const cutOf = async (ctx: RunCtx) => {
    const packet = await buildPacket(EVENT, [OPEN_V1, CLOSED_V2], packetDeps({ ctx }), {
      root: directories("packets"),
      cut: true,
    });
    return JSON.parse(readFileSync(join(packet.dir, "packet-status.json"), "utf8")).cut;
  };
  expect(await cutOf(later)).toEqual([
    "thread-0.md (slack:C1/1): no message is dated at or before the cut",
  ]);
  // Control: the thread with messages before the cut is not named.
  expect(await cutOf(ctxStub)).toEqual([]);
});
