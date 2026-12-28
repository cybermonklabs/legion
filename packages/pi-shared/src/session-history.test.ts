import { expect, mock, test } from "bun:test";
import {
  hostSessionHistoryErrorMock,
  TestSessionHistoryNotLoadedError,
} from "../test/host-registry";

mock.module(
  "@oh-my-pi/pi-coding-agent/session/session-history-error",
  () => hostSessionHistoryErrorMock
);
const history = await import("./session-history");
const { historyFence, isHistoryNotLoaded, readHistory } = history;

test("the reducer throws the host's canonical constructor, not a bundled duplicate", () => {
  const error = historyFence("read example");
  expect(error).toBeInstanceOf(TestSessionHistoryNotLoadedError);
  expect(isHistoryNotLoaded(error)).toBe(true);
  expect(isHistoryNotLoaded(Object.assign(new Error("not the fence"), { name: error.name }))).toBe(
    false
  );
});

test("a reducer's fence is a deliberate eviction unless told the state or entries do not match", () => {
  const evicted = historyFence("read example");
  const mismatch = historyFence("read example", false);
  if (
    !(evicted instanceof TestSessionHistoryNotLoadedError) ||
    !(mismatch instanceof TestSessionHistoryNotLoadedError)
  ) {
    throw new Error("the fence is not the host's class");
  }
  expect(evicted.pastBound).toBe(true);
  expect(mismatch.pastBound).toBe(false);
});

test("loads and retries only the pure read before applying effects once", async () => {
  let loaded = false;
  let reads = 0;
  let loads = 0;
  let effects = 0;
  const order: string[] = [];
  const manager = {
    getSessionId: () => "ses_example",
    isHistoryLoaded: () => loaded,
    async loadHistory(reason?: string) {
      loads++;
      order.push(reason ?? "");
      loaded = true;
    },
  };
  const answer = await readHistory(
    manager,
    () => {
      reads++;
      if (!loaded) throw historyFence("read example");
      return "complete";
    },
    "example bound"
  );
  effects++;
  expect(answer).toBe("complete");
  expect([reads, loads, effects]).toEqual([2, 1, 1]);
  expect(order).toEqual(["example bound"]);
});

test("an unrelated error or a fence on already-loaded history never retries effects", () => {
  let loads = 0;
  const manager = {
    getSessionId: () => "ses_example",
    isHistoryLoaded: () => true,
    async loadHistory() {
      loads++;
    },
  };
  expect(() =>
    readHistory(
      manager,
      () => {
        throw historyFence("still missing");
      },
      "test"
    )
  ).toThrow(TestSessionHistoryNotLoadedError);
  expect(() =>
    readHistory(
      { ...manager, isHistoryLoaded: () => false },
      () => {
        throw new Error("actual bug");
      },
      "test"
    )
  ).toThrow("actual bug");
  expect(loads).toBe(0);
});

test("a load the host moves to another session during answers that it moved and never runs the read on the session it moved to", async () => {
  let session = "ses_asked";
  let loaded = false;
  const readOn: string[] = [];
  const manager = {
    getSessionId: () => session,
    isHistoryLoaded: () => loaded,
    async loadHistory() {
      session = "ses_moved_to";
      loaded = true;
    },
  };
  const answer = await readHistory(
    manager,
    () => {
      readOn.push(session);
      if (!loaded) throw historyFence("read example");
      return "the moved-to session's answer";
    },
    "example bound"
  );
  expect(answer).toBe(history.HISTORY_MOVED);
  expect(readOn).toEqual(["ses_asked"]);
});

test("a read that answers undefined after a load on the same session hands back that answer, not the moved marker", async () => {
  let loaded = false;
  const manager = {
    getSessionId: () => "ses_asked",
    isHistoryLoaded: () => loaded,
    async loadHistory() {
      loaded = true;
    },
  };
  const answer = await readHistory(
    manager,
    () => {
      if (!loaded) throw historyFence("read example");
      return undefined;
    },
    "example bound"
  );
  expect(answer).toBeUndefined();
  expect(answer === history.HISTORY_MOVED).toBe(false);
});
