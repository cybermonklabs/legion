import { expect, test } from "bun:test";
import type { DispatchExchange } from "./served-rows-dispatch-proxy";
import { postedEachOutcomeOnceBy } from "./served-rows-receipts";
import type { OwnedProcess } from "./session-recovery-host";

const fresh: OwnedProcess = { pid: 22436, start: "245976" };
const killed: OwnedProcess = { pid: 16930, start: "50220" };
const actor = { kind: "session", id: "90442313-a04a-41e7-a203-6d7133435d16" };

let seq = 0;

function post(body: Record<string, unknown>, by = fresh, status = 200): DispatchExchange {
  seq += 1;
  return {
    seq,
    at: seq,
    method: "POST",
    path: "/api/v2/messages/692bd049-db31-40ec-94fe-ec9c81c00507/deliveries/1/write-receipts",
    caller: { role: "plugin", pid: by.pid, start: by.start, argv: [] },
    outcome: "forwarded",
    status,
    body: JSON.stringify(body),
  };
}

const written = (by = fresh, status = 200) => post({ actor }, by, status);
const taken = (reason = "row_unsaved") => post({ actor, taken: { reason } });

test("a Send whose echo proved its take gets a taken receipt, then a written one, once each", () => {
  expect(postedEachOutcomeOnceBy([taken(), written()], fresh, true)).toBe(true);
});

test("a Send taken by its row gets its written receipt once", () => {
  expect(postedEachOutcomeOnceBy([written()], fresh, false)).toBe(true);
});

test("a Send whose take its echo proved may get its written receipt alone", () => {
  expect(postedEachOutcomeOnceBy([written()], fresh, true)).toBe(true);
});

test("a written receipt posted twice is no outcome once", () => {
  expect(postedEachOutcomeOnceBy([written(), written()], fresh, false)).toBe(false);
  expect(postedEachOutcomeOnceBy([taken(), written(), written()], fresh, true)).toBe(false);
});

test("a taken receipt posted twice is no outcome once", () => {
  expect(postedEachOutcomeOnceBy([taken(), taken(), written()], fresh, true)).toBe(false);
});

test("a taken receipt of a Send that only its row proved taken is refused", () => {
  expect(postedEachOutcomeOnceBy([taken(), written()], fresh, false)).toBe(false);
});

test("a taken receipt after the written one is refused", () => {
  expect(postedEachOutcomeOnceBy([written(), taken()], fresh, true)).toBe(false);
});

test("a taken receipt with a report other than row_unsaved is refused", () => {
  expect(postedEachOutcomeOnceBy([taken("turn_incomplete"), written()], fresh, true)).toBe(false);
});

test("a Send with no written receipt is refused", () => {
  expect(postedEachOutcomeOnceBy([], fresh, false)).toBe(false);
  expect(postedEachOutcomeOnceBy([taken()], fresh, true)).toBe(false);
});

test("a written receipt of the killed server, or one Dispatch refused, is refused", () => {
  expect(postedEachOutcomeOnceBy([written(killed)], fresh, false)).toBe(false);
  expect(postedEachOutcomeOnceBy([written(fresh, 409)], fresh, false)).toBe(false);
  expect(postedEachOutcomeOnceBy([written()], undefined, false)).toBe(false);
});

test("a post the proxy dropped, which never reached Dispatch, counts for nothing", () => {
  const dropped = { ...written(), outcome: "dropped" as const };
  expect(postedEachOutcomeOnceBy([dropped, written()], fresh, false)).toBe(true);
});
