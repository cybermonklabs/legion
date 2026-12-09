import { afterEach, beforeEach, expect, test } from "bun:test";
import {
  ENVOY_PLUGIN_INTERFACE_KEY,
  ENVOY_PLUGIN_INTERFACE_VERSION,
  envoyPluginInterface,
  resetEnvoyPluginInterfaceForTests,
} from "./interface";
import type { AnySessionReducer, PiApi, SessionReducer } from "./pi-types";
import { declareSessionReducers, type ReducerManager, readReducer } from "./session-reducers";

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

beforeEach(resetEnvoyPluginInterfaceForTests);
afterEach(resetEnvoyPluginInterfaceForTests);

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

test("copies and re-bound factories register each reducer and its carry rule once", () => {
  const registered: AnySessionReducer[] = [];
  const carried: string[] = [];
  const pi = {
    registerSessionReducer: (reducer: AnySessionReducer) => {
      registered.push(reducer);
    },
    registerCarryRule: (name: string) => {
      carried.push(name);
    },
  };
  declareSessionReducers(pi, ["example-entry"], [SUM]);
  declareSessionReducers(pi, ["example-entry"], [{ ...SUM }]);
  declareSessionReducers(pi, ["example-entry"], [SUM]);

  expect(registered).toEqual([SUM]);
  expect(carried).toEqual(["example-entry"]);
  expect(envoyPluginInterface().sessionReducers.get(SUM.id)).toBe(SUM);
});

test("a later copy supplies the first copy's object to each read's own manager", () => {
  declareSessionReducers({ registerSessionReducer: () => undefined }, [], [SUM]);
  const supplied: AnySessionReducer[] = [];
  const manager = (sum: number): ReducerManager => ({
    getEntries: () => {
      throw new Error("a reducer read must not walk history here");
    },
    readReducer(reducer, query) {
      supplied.push(reducer as AnySessionReducer);
      return reducer.read({ sum } as never, 0, query);
    },
  });
  const later = { ...SUM, read: () => -1 };

  expect(readReducer(manager(13), later, 2)).toBe(15);
  expect(readReducer(manager(29), later, 3)).toBe(32);
  expect(supplied).toEqual([SUM, SUM]);
});

test("reads resolve the current interface and pass history fences through unchanged", () => {
  const fence = new Error("the canonical reducer's history fence");
  const fenced = {
    ...SUM,
    read: (): number => {
      throw fence;
    },
  };
  declareSessionReducers({ registerSessionReducer: () => undefined }, [], [fenced]);
  const manager: ReducerManager = {
    getEntries: () => [],
    readReducer: (reducer, query) => reducer.read({ sum: 7 } as never, 0, query),
  };
  let caught: unknown;
  try {
    readReducer(manager, SUM, 1);
  } catch (error) {
    caught = error;
  }
  expect(caught).toBe(fence);

  resetEnvoyPluginInterfaceForTests();
  declareSessionReducers({ registerSessionReducer: () => undefined }, [], [SUM]);
  expect(readReducer(manager, fenced, 1)).toBe(8);
});

test("a foreign interface with no reducer field is left untouched and registers nothing", () => {
  const foreign = { version: ENVOY_PLUGIN_INTERFACE_VERSION - 1, publishers: ["older"] };
  (globalThis as Record<symbol, unknown>)[ENVOY_PLUGIN_INTERFACE_KEY] = foreign;
  const registered: AnySessionReducer[] = [];
  const carried: string[] = [];
  declareSessionReducers(
    {
      registerSessionReducer: (reducer) => {
        registered.push(reducer);
      },
      registerCarryRule: (name) => {
        carried.push(name);
      },
    },
    ["example-entry"],
    [SUM]
  );
  const manager: ReducerManager = {
    getEntries: () => [],
    readReducer: (reducer, query) => {
      expect<unknown>(reducer).toBe(SUM);
      return reducer.read({ sum: 17 } as never, 0, query);
    },
  };
  expect(readReducer(manager, SUM, 2)).toBe(19);
  expect(registered).toEqual([]);
  expect(carried).toEqual([]);
  expect<unknown>(envoyPluginInterface()).toBe(foreign);
  expect(Object.hasOwn(foreign, "sessionReducers")).toBe(false);
});

test("a host's unrelated ownership collision still throws and publishes no declaration", () => {
  const collision = new Error("another extension owns example.sum");
  expect(() =>
    declareSessionReducers(
      {
        registerSessionReducer: () => {
          throw collision;
        },
      },
      [],
      [SUM]
    )
  ).toThrow(collision);
  expect(envoyPluginInterface().sessionReducers.has(SUM.id)).toBe(false);
});

test("a host without reducers keeps carry rules and local full-history folds unchanged", () => {
  const carried: string[] = [];
  const pi: Pick<PiApi, "registerCarryRule" | "registerSessionReducer"> = {
    registerCarryRule: (name) => {
      carried.push(name);
    },
  };
  declareSessionReducers(pi, ["example-entry"], [SUM]);
  expect(carried).toEqual([]);
  declareSessionReducers({ registerSessionReducer: () => undefined }, [], [SUM]);
  expect(
    readReducer(
      { getEntries: () => [{ id: "local", value: 11 }] },
      { ...SUM, read: (state) => state.sum * 3 },
      undefined
    )
  ).toBe(33);
});
