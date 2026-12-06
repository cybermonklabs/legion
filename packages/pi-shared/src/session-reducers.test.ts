import { expect, test } from "bun:test";
import type { SessionReducer } from "./pi-types";
import { readReducer } from "./session-reducers";

const SUM: SessionReducer<{ sum: number }, number, number> = {
  id: "example.sum",
  version: 1,
  scope: "file",
  retains: "the sum of all values",
  init: () => ({ sum: 0 }),
  step(state, entry) {
    if (typeof entry.value === "number") state.sum += entry.value;
  },
  read: (state, _now, add) => state.sum + add,
  validate: (state): state is { sum: number } =>
    typeof state === "object" && state !== null && "sum" in state && typeof state.sum === "number",
};

test("an older host folds full history with file and path scope", () => {
  const manager = {
    getEntries: () => [
      { id: "a", value: 3 },
      { id: "b", value: 5 },
    ],
    getBranch: () => [{ id: "a", value: 3 }],
  };
  expect(readReducer(manager, SUM, 2)).toBe(10);
  expect(readReducer(manager, { ...SUM, scope: "path" }, 2)).toBe(5);
});
