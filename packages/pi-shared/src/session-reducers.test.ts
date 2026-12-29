import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { logger } from "@oh-my-pi/pi-utils";
import {
  ENVOY_PLUGIN_INTERFACE_KEY,
  envoyPluginInterface,
  resetEnvoyPluginInterfaceForTests,
} from "./interface";
import { LOOP_SLICE_MS } from "./loop-slice";
import type { AnySessionReducer, SessionReducer } from "./pi-types";
import {
  declareSessionReducers,
  type ReducerManager,
  readReducer,
  readReducersAhead,
} from "./session-reducers";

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

type DeclaringPi = Parameters<typeof declareSessionReducers>[0];

const READS_REDUCERS: DeclaringPi = {
  registerSessionReducer: () => undefined,
  sessionReducerReads: 1,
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

test("an older host's later read takes in what the session appended, and a branch move folds again", () => {
  const root = { id: "a", value: 3 };
  const entries: Record<string, unknown>[] = [root];
  const branch: Record<string, unknown>[] = [root];
  const manager = { getEntries: () => entries, getBranch: () => branch };
  const path = { ...SUM, scope: "path" as const };
  expect(readReducer(manager, SUM, 0)).toBe(3);
  expect(readReducer(manager, path, 0)).toBe(3);
  const appended = { id: "b", value: 5 };
  entries.push(appended);
  branch.push(appended);
  expect(readReducer(manager, SUM, 0)).toBe(8);
  expect(readReducer(manager, path, 0)).toBe(8);
  const moved = { id: "c", value: 7 };
  entries.push(moved);
  branch.splice(1, 1, moved);
  expect(readReducer(manager, SUM, 0)).toBe(15);
  expect(readReducer(manager, path, 0)).toBe(10);
});

test("an older host's read-ahead folds the entries a read would fold, so the read after it steps none", async () => {
  let steps = 0;
  const counting: SessionReducer<{ sum: number }, number, number> = {
    ...SUM,
    id: "example.counting",
    step(state, entry, context) {
      steps += 1;
      SUM.step(state, entry, context);
    },
  };
  const entries = Array.from({ length: 5 }, (_, index) => ({ id: `e${index}`, value: index }));
  const manager = {
    getSessionId: () => "ses_example",
    getEntries: () => entries,
    getBranch: () => entries,
  };
  await readReducersAhead(manager, [counting as AnySessionReducer]);
  expect(steps).toBe(5);
  expect(readReducer(manager, counting, 0)).toBe(10);
  expect(steps).toBe(5);
  const host = (() => 0) as unknown as NonNullable<ReducerManager["readReducer"]>;
  await readReducersAhead({ ...manager, readReducer: host }, [counting as AnySessionReducer]);
  expect(steps).toBe(5);
});

type OnPathIds = SessionReducer<{ ids: string[] }, string[], undefined>;

async function withSlowSteps(
  slow: readonly string[],
  body: (reducer: OnPathIds, spendSlice: () => void) => Promise<void>
): Promise<void> {
  const realNow = performance.now.bind(performance);
  let skipped = 0;
  const spendSlice = () => {
    skipped += LOOP_SLICE_MS;
  };
  const clock = spyOn(performance, "now").mockImplementation(() => realNow() + skipped);
  try {
    await body(
      {
        id: "example.on-path-ids",
        version: 1,
        scope: "file",
        retains: "the ids of the entries on the active branch",
        init: () => ({ ids: [] }),
        step(state, entry, { onPath }) {
          if (slow.includes(String(entry.id))) spendSlice();
          if (onPath) state.ids.push(String(entry.id));
        },
        read: (state) => state.ids,
        validate: (state): state is { ids: string[] } =>
          typeof state === "object" && state !== null && "ids" in state && Array.isArray(state.ids),
      },
      spendSlice
    );
  } finally {
    clock.mockRestore();
  }
}

test("an older host's read after a part-done read-ahead whose leaf moved back folds again", () =>
  withSlowSteps(["b"], async (reducer) => {
    const [r, a, b, c] = ["r", "a", "b", "c"].map((id) => ({ id }));
    const entries: Record<string, unknown>[] = [r, a];
    let branch: Record<string, unknown>[] = [r, a];
    const manager = {
      getSessionId: () => "ses_example",
      getEntries: () => entries,
      getBranch: () => branch,
    };
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a"]);
    entries.push(b, c);
    branch = [r, a, b, c];
    const ahead = readReducersAhead(manager, [reducer as AnySessionReducer]);
    branch = [r, a];
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a"]);
    await ahead;
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a"]);
  }));

test("an older host's read-ahead that a read finished while it yielded keeps that read's branch", () =>
  withSlowSteps(["b"], async (reducer) => {
    const [r, a, b, c, d, e] = ["r", "a", "b", "c", "d", "e"].map((id) => ({ id }));
    const entries: Record<string, unknown>[] = [r, a];
    let branch: Record<string, unknown>[] = [r, a];
    const manager = {
      getSessionId: () => "ses_example",
      getEntries: () => entries,
      getBranch: () => branch,
    };
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a"]);
    entries.push(b, c);
    branch = [r, a, b, c];
    const ahead = readReducersAhead(manager, [reducer as AnySessionReducer]);
    entries.push(d);
    branch = [r, a, b, c, d];
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a", "b", "c", "d"]);
    await ahead;
    entries.push(e);
    branch = [r, a, b, c, e];
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a", "b", "c", "e"]);
  }));

test("an older host's read-ahead stops once another read-ahead takes its walk over", () =>
  withSlowSteps(["b", "x"], async (reducer, spendSlice) => {
    const [r, a, b, c, x, y] = ["r", "a", "b", "c", "x", "y"].map((id) => ({ id }));
    const entries: Record<string, unknown>[] = [r, a];
    let branch: Record<string, unknown>[] = [r, a];
    let onEntries = () => {};
    const manager = {
      getSessionId: () => "ses_example",
      getEntries: () => {
        onEntries();
        return entries;
      },
      getBranch: () => branch,
    };
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a"]);
    entries.push(b, c);
    branch = [r, a, b, c];
    const first = readReducersAhead(manager, [reducer as AnySessionReducer]);
    entries.push(x, y);
    branch = [r, a, b, c, x, y];
    onEntries = spendSlice;
    const second = readReducersAhead(manager, [reducer as AnySessionReducer]);
    onEntries = () => {};
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a", "b", "c", "x", "y"]);
    await Promise.all([first, second]);
    expect(readReducer(manager, reducer, undefined)).toEqual(["r", "a", "b", "c", "x", "y"]);
  }));

test("an older host's read-ahead whose host moves to another session between its reducers reads nothing of the session it moved to", () =>
  withSlowSteps(["b"], async (first) => {
    const second: OnPathIds = { ...first, id: "example.second-on-path-ids" };
    const entries = ["r", "a", "b", "c"].map((id) => ({ id }));
    let session = "ses_ahead";
    const readOn: string[] = [];
    const manager = {
      getSessionId: () => session,
      getEntries: () => {
        readOn.push(session);
        return entries;
      },
      getBranch: () => {
        readOn.push(session);
        return entries;
      },
    };
    const ahead = readReducersAhead(manager, [
      first as AnySessionReducer,
      second as AnySessionReducer,
    ]);
    session = "ses_moved_to";
    await ahead;
    expect(readOn).toEqual(["ses_ahead", "ses_ahead"]);
  }));

test("re-bound factories and copies hand the host the first copy's object and add no carry rule", () => {
  const registered: AnySessionReducer[] = [];
  const carried: string[] = [];
  const pi = {
    ...READS_REDUCERS,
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

  expect(registered).toHaveLength(3);
  for (const reducer of registered) expect(reducer).toBe(SUM);
  expect(carried).toEqual(["example-entry"]);
  expect(envoyPluginInterface().sessionReducers.get(SUM.id)).toBe(SUM);
});

function declareLaterCopy(refusal: unknown): AnySessionReducer[] {
  declareSessionReducers(READS_REDUCERS, [], [SUM]);
  const handed: AnySessionReducer[] = [];
  const carried: string[] = [];
  declareSessionReducers(
    {
      ...READS_REDUCERS,
      registerSessionReducer: (reducer: AnySessionReducer) => {
        handed.push(reducer);
        throw refusal;
      },
      registerCarryRule: (name: string) => {
        carried.push(name);
      },
    },
    ["example-entry"],
    [{ ...SUM }]
  );
  expect(carried).toEqual([]);
  expect(envoyPluginInterface().sessionReducers.get(SUM.id)).toBe(SUM);
  return handed;
}

test("an older host's refusal of a copy at another path is caught, and that copy declares nothing", () => {
  const refusal = new Error(
    'Session reducer "example.sum" belongs to "/first/plugin.ts"; "/later/plugin.ts" cannot register it'
  );
  expect(declareLaterCopy(refusal)).toEqual([SUM]);
});

test("a host's ownership refusal is caught by its code", () => {
  const refusal = Object.assign(new Error("any text"), { code: "SESSION_REDUCER_OWNED" });
  expect(declareLaterCopy(refusal)).toEqual([SUM]);
});

test("any other error from a later copy's registration propagates", () => {
  const older =
    'Session reducer "example.sum" belongs to "/first/plugin.ts"; "/later/plugin.ts" cannot register it';
  for (const error of [
    new Error("the host failed for another reason"),
    Object.assign(new Error(older), { code: "ANOTHER_CODE" }),
    new Error(older.replace("example.sum", "example.other")),
    "a thrown string",
  ]) {
    resetEnvoyPluginInterfaceForTests();
    expect(() => declareLaterCopy(error)).toThrow();
  }
});

test("a later copy supplies the first copy's object to each read's own manager", () => {
  declareSessionReducers(READS_REDUCERS, [], [SUM]);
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
  declareSessionReducers(READS_REDUCERS, [], [fenced]);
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
  declareSessionReducers(READS_REDUCERS, [], [SUM]);
  expect(readReducer(manager, fenced, 1)).toBe(8);
});

test("a deployed v10 interface with no reducer field is left untouched and registers nothing", () => {
  const foreign = { version: 10, publishers: ["older"] };
  (globalThis as Record<symbol, unknown>)[ENVOY_PLUGIN_INTERFACE_KEY] = foreign;
  const registered: AnySessionReducer[] = [];
  const carried: string[] = [];
  declareSessionReducers(
    {
      ...READS_REDUCERS,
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
        ...READS_REDUCERS,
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

test("a host with carry rules and no reducers hears none for every kind once, and folds locally", () => {
  const carried: [string, unknown][] = [];
  const pi: DeclaringPi = {
    registerCarryRule: (name, rule) => {
      carried.push([name, rule]);
    },
  };
  declareSessionReducers(pi, ["example-entry", "example-other"], [SUM]);
  declareSessionReducers(pi, ["example-entry", "example-other"], [{ ...SUM }]);
  expect(carried).toEqual([
    ["example-entry", "none"],
    ["example-other", "none"],
  ]);
  expect(
    readReducer(
      { getEntries: () => [{ id: "local", value: 11 }] },
      { ...SUM, read: (state) => state.sum * 3 },
      undefined
    )
  ).toBe(33);
});

test("a host that offers reducers and does not say it reads through them is given none, only the carry rules", () => {
  for (const sessionReducerReads of [undefined, 0]) {
    resetEnvoyPluginInterfaceForTests();
    const registered: AnySessionReducer[] = [];
    const carried: [string, unknown][] = [];
    const pi: DeclaringPi = {
      registerSessionReducer: (reducer) => {
        registered.push(reducer);
      },
      registerCarryRule: (name, rule) => {
        carried.push([name, rule]);
      },
      ...(sessionReducerReads !== undefined && { sessionReducerReads }),
    };
    declareSessionReducers(pi, ["example-entry"], [SUM]);
    declareSessionReducers(pi, ["example-entry"], [{ ...SUM }]);
    expect(registered).toEqual([]);
    expect(carried).toEqual([["example-entry", "none"]]);
  }
});

test("a carry rule the host refuses is warned about once and leaves every other kind declared none", () => {
  const warnings: { readonly message: string; readonly context: unknown }[] = [];
  const stopSink = logger.registerLogSink((event) => {
    if (event.level === "warn") warnings.push({ message: event.message, context: event.context });
  });
  try {
    for (const host of ["session reducers", "carry rules only"]) {
      resetEnvoyPluginInterfaceForTests();
      warnings.splice(0);
      const carried: [string, unknown][] = [];
      const registerCarryRule = (name: string, rule: unknown) => {
        if (name === "example-refused") throw new TypeError("registerCarryRule: unknown option");
        carried.push([name, rule]);
      };
      const pi: DeclaringPi =
        host === "session reducers"
          ? { ...READS_REDUCERS, registerCarryRule }
          : { registerCarryRule };
      expect(() =>
        declareSessionReducers(pi, ["example-entry", "example-refused", "example-other"], [SUM])
      ).not.toThrow();
      expect(carried, host).toEqual([
        ["example-entry", "none"],
        ["example-other", "none"],
      ]);
      expect(warnings, host).toEqual([
        {
          message: "the host refused a carry rule; its resume records copy that kind whole",
          context: { name: "example-refused", error: "registerCarryRule: unknown option" },
        },
      ]);
    }
  } finally {
    stopSink();
  }
});
