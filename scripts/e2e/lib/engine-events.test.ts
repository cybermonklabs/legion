import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type EngineEventType, engineEventProblems, transportedEvent } from "./engine-events";

const fixtures = JSON.parse(
  readFileSync(
    join(import.meta.dir, "../../../packages/contracts/fixtures/engine-events/events.json"),
    "utf8"
  )
) as Record<EngineEventType, Record<string, unknown>[]>;

test("every engine event fixture of the contract meets its payload definition", () => {
  const types = Object.keys(fixtures) as EngineEventType[];
  expect(types.sort()).toEqual([
    "issue.close_basis",
    "pull_request.finalized",
    "work.obligation_opened",
    "work.session_requested",
  ]);
  for (const type of types) {
    for (const payload of fixtures[type]) expect(engineEventProblems(type, payload)).toEqual([]);
  }
});

test("a session request payload off its definition is refused, naming the field", () => {
  const [requested] = fixtures["work.session_requested"];
  const { run_epoch: _, ...withoutEpoch } = requested;
  for (const [payload, field] of [
    [{ ...requested, payload_summary: "" }, ""],
    [withoutEpoch, "run_epoch"],
    [{ ...requested, mode: "a3" }, "mode"],
    [{ ...requested, mode_epoch: 0 }, "mode_epoch"],
    [{ ...requested, decision_id: "not-a-uuid" }, "decision_id"],
    [{ ...requested, runtime_handle: "rh_short" }, "runtime_handle"],
  ] as const) {
    const problems = engineEventProblems("work.session_requested", payload);
    expect(problems.length).toBeGreaterThan(0);
    expect(problems.join("\n")).toContain(field);
  }
  expect(engineEventProblems("issue.close_basis", requested)).not.toEqual([]);
});

test("a stored message gives Dispatch's event envelope, whose payload is the engine payload", () => {
  const [requested] = fixtures["work.session_requested"];
  const event = {
    id: 7,
    issue_key: "ENG-1",
    project: "ENG",
    seq: 4,
    type: "work.session_requested",
    actor: { kind: "session", id: "engine-contract-architect" },
    notify: false,
    created_at: "2026-12-24T08:00:00Z",
    payload: requested,
  };
  expect(
    transportedEvent(JSON.stringify({ event_id: "dispatch-7", payload: JSON.stringify(event) }))
  ).toEqual(event);
  expect(() => transportedEvent(JSON.stringify(event))).toThrow("payload string");
});
