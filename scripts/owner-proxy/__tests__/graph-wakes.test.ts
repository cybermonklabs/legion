import { beforeEach, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  actorOf,
  appendWake,
  pathsOpenOn,
  previousOf,
  readWakes,
  type WakeRecord,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/wakes.ts";
import { Unreadable } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { Findings } from "../../owner-proxy-audit/findings.ts";
import { wakeActors } from "../../owner-proxy-audit/state-dir.ts";
import { A, B } from "./fixtures/graph-kind.ts";

const scratch = temporaryDirectories("graph-wakes");
let state: string;
beforeEach(() => {
  state = scratch();
});

const ACTOR = { kind: "session", id: "01930000-0000-7000-8000-0000000000aa" };

function readable(at: string, owner: string[], waiting_on: string[]): WakeRecord {
  return {
    at,
    source: "graph_items",
    ok: true,
    owner,
    waiting_on,
    items: new Set([...owner, ...waiting_on]).size,
    listed: [],
    running: 0,
    waiting: 0,
    dispatch_actor: ACTOR,
  };
}

function failed(at: string, reason: string): WakeRecord {
  return { at, source: "graph_items", ok: false, reason, dispatch_actor: ACTOR };
}

test("each wake's line is read back as written, and wakeActors reads its actor", async () => {
  const wakes = [
    readable("2026-12-10T11:00:00.000Z", [A], [A, B]),
    failed("2026-12-10T11:05:00.000Z", "ctx open --owner exited 1"),
  ];
  for (const wake of wakes) await appendWake(state, wake);
  expect(await readWakes(state)).toEqual(wakes);
  const findings = new Findings();
  const actors = await wakeActors(
    state,
    new Date("2026-12-10T11:00:00.000Z"),
    new Date("2026-12-10T12:00:00.000Z"),
    findings
  );
  expect([...actors]).toEqual([`session ${ACTOR.id}`]);
  expect(findings.unknown).toEqual([]);
  await appendWake(state, {
    ...failed("2026-12-10T11:10:00.000Z", "dispatch whoami failed"),
    dispatch_actor: null,
  });
  const blind = new Findings();
  await wakeActors(
    state,
    new Date("2026-12-10T11:00:00.000Z"),
    new Date("2026-12-10T12:00:00.000Z"),
    blind
  );
  expect(blind.unknown).toEqual([expect.stringContaining("names no Dispatch actor")]);
});

test("a wake record of another shape stops the read, never reads as no earlier read", async () => {
  writeFileSync(
    join(state, "wakes.jsonl"),
    `${JSON.stringify({ at: "2026-12-10T11:00:00.000Z", source: "graph_items", ok: true, waiting_on: [A] })}\n`
  );
  await expect(readWakes(state)).rejects.toThrow(
    "wakes.jsonl record 1: a readable wake without its paths and counts"
  );
});

test("a wake record with no actor field reads, and one whose actor is malformed stops the read", async () => {
  const { dispatch_actor: _, ...before } = readable("2026-12-10T11:00:00.000Z", [A], [A]);
  writeFileSync(join(state, "wakes.jsonl"), `${JSON.stringify(before)}\n`);
  expect((await readWakes(state))[0]?.dispatch_actor).toBeNull();
  for (const actor of [{ kind: "session" }, { kind: "session", id: "" }, "session x"]) {
    writeFileSync(
      join(state, "wakes.jsonl"),
      `${JSON.stringify({ ...before, dispatch_actor: actor })}\n`
    );
    await expect(readWakes(state)).rejects.toThrow("a dispatch_actor without its kind and id");
  }
});

test("the previous read is the latest wake whose graph read was readable", () => {
  const wakes = [
    readable("2026-12-10T11:00:00.000Z", [], [B]),
    failed("2026-12-10T11:05:00.000Z", "x"),
  ];
  expect(previousOf(wakes)).toEqual({ owner: [], waiting_on: [B] });
  expect(previousOf([failed("2026-12-10T11:05:00.000Z", "x")])).toBeNull();
});

test("the actor is the session dispatch whoami names, and none when it names no session", () => {
  expect(actorOf(`Session ${ACTOR.id} acts for ada@example.org: more`)).toEqual(ACTOR);
  expect(actorOf("Dispatch answered no identity")).toBeNull();
});

test("the records open on a day are those of each readable wake before the day ended", () => {
  const wakes = [
    readable("2026-12-08T23:00:00.000Z", [A], []),
    failed("2026-12-09T06:00:00.000Z", "ctx open --owner exited 1"),
    readable("2026-12-09T12:00:00.000Z", [], [B]),
    readable("2026-12-10T01:00:00.000Z", [], ["questions/c.md"]),
  ];
  expect(pathsOpenOn(wakes, "2026-12-09").sort()).toEqual([A, B]);
  expect(() => pathsOpenOn(wakes, "2026-12-08")).toThrow(Unreadable);
  expect(() => pathsOpenOn(wakes.slice(1), "2026-12-09")).toThrow(
    "no readable wake at or before 2026-12-09T00:00:00Z"
  );
});
