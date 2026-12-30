import { afterEach, describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { CENSUS_ROWS, main } from "./github-budget";

const directory = temporaryDirectories("github-budget");

type Run = { code: number; stdout: string; stderr: string };

async function run(argv: string[], env: Record<string, string> = {}): Promise<Run> {
  const said = { stdout: "", stderr: "" };
  const code = await main(argv, env, {
    out: (text) => {
      said.stdout += text;
    },
    err: (text) => {
      said.stderr += text;
    },
  });
  return { code, ...said };
}

type Measured = {
  test: string;
  caller: string;
  unit: "event" | "pass";
  rest: readonly [number, number];
  graphql: readonly [number, number];
  open?: 0;
};

const COMPLETE_READ = "TestTheWindowsCompleteReadCallsAtTenTimes";

const MEASURED: readonly Measured[] = [
  {
    test: "TestMergeStateCallsAtTenTimes",
    caller: "merge_state",
    unit: "event",
    rest: [0, 0],
    graphql: [10, 90],
  },
  {
    test: COMPLETE_READ,
    caller: "merge_window",
    unit: "pass",
    rest: [20, 20],
    graphql: [4, 4],
  },
  {
    test: COMPLETE_READ,
    caller: "merge_window_list",
    unit: "pass",
    rest: [0, 0],
    graphql: [18, 171],
  },
  {
    test: "TestTheWindowsReadinessReadCallsAtTenTimes",
    caller: "merge_window",
    unit: "pass",
    rest: [0, 0],
    graphql: [80, 800],
  },
  {
    test: "TestTheParentPullRequestReadCallsAtTenTimes",
    caller: "parent_pull_requests",
    unit: "pass",
    rest: [2, 20],
    graphql: [0, 0],
  },
  {
    test: "TestTheDeliveryReconcileCallsAtTenTimes",
    caller: "delivery_reconcile",
    unit: "event",
    rest: [1, 1],
    graphql: [0, 0],
  },
  {
    test: "TestAPushsIntakeCallsAtTenTimes/to_the_base",
    caller: "webhook_intake",
    unit: "event",
    rest: [0, 0],
    graphql: [0, 0],
  },
  {
    test: "TestAPushsIntakeCallsAtTenTimes/to_a_pull_request",
    caller: "webhook_intake",
    unit: "event",
    rest: [1, 1],
    graphql: [0, 0],
  },
  {
    test: "TestTheMergeBotsFirstSweepCallsAtTenTimes",
    caller: "merge_bot",
    unit: "event",
    rest: [0, 0],
    graphql: [18, 171],
  },
];

function linesLog(measured: readonly Measured[] = MEASURED, open = 1707): string {
  const tests = [...new Set(measured.map(({ test }) => test))];
  const printed = (line: Measured, size: 0 | 1) =>
    `    calls_at_ten_times_test.go:9: ${JSON.stringify({ caller: line.caller, unit: line.unit, open: line.open ?? (size === 0 ? open : 10 * open), rest: line.rest[size], graphql: line.graphql[size] })}`;
  return tests
    .flatMap((test) => {
      const lines = measured.filter((line) => line.test === test);
      return [
        `=== RUN   ${test}`,
        ...lines.filter((line) => line.open === 0).map((line) => printed(line, 0)),
        ...([0, 1] as const).flatMap((size) => [
          `=== NAME  ${test}/${size === 0 ? open : 10 * open}_open`,
          ...lines.filter((line) => line.open !== 0).map((line) => printed(line, size)),
        ]),
        `--- PASS: ${test.split("/")[0]} (0.10s)`,
      ];
    })
    .join("\n");
}

const CENSUS = "TestEveryGitHubCallerCountsUnderItsOwnKind";

function censusLog(rows: Readonly<Record<string, readonly string[]>> = CENSUS_ROWS): string {
  return [
    `=== RUN   ${CENSUS}`,
    ...Object.entries(rows).flatMap(([row, callers]) => [
      `=== RUN   ${CENSUS}/${row}`,
      ...(callers.length === 0
        ? []
        : [
            `    github_callers_test.go:9: a row: the counter recorded map[${callers.map((caller) => `${caller}:2`).join(" ")}]`,
          ]),
    ]),
    `--- PASS: ${CENSUS} (3.00s)`,
    ...Object.keys(rows).map((row) => `    --- PASS: ${CENSUS}/${row} (0.01s)`),
  ].join("\n");
}

const REST = {
  merge_state: 20,
  merge_window: 400,
  delivery_reconcile: 60,
  parent_pull_requests: 24,
  webhook_intake: 30,
  api: 7,
  results: 3,
  ci_results_repair: 12,
};
const GRAPHQL = { merge_state: 80, merge_window: 1100, merge_bot: 40 };

type Count = { count: number; source: string; most?: number; caller?: string };

function counted(count: number, more: Partial<Count> = {}): Count {
  return { count, source: "a query", ...more };
}

function fileLists(aged: number, afterBaseMove: number, byEvent: number) {
  const caller = "merge_window";
  return {
    merge_window_files_aged: counted(aged, { caller, most: 240 }),
    merge_window_files_after_base_move: counted(afterBaseMove, { caller, most: 360 }),
    merge_window_files_by_event: counted(byEvent, { caller }),
  };
}

const EVENTS = {
  base_pushes: counted(5),
  pull_request_pushes_without_issue: counted(20),
  process_starts: counted(1),
  window_passes: counted(10),
  readiness_sweeps: counted(11),
  parent_passes: counted(12),
  reconcile_heads: counted(60),
};

function inputs() {
  return {
    hour: {
      build: "a-build",
      from: "2026-01-05T00:00:00.000Z",
      to: "2026-01-06T00:00:00.000Z",
      leaves: ["ci_reconcile"],
      installations: {
        A: {
          rest: {
            at: "2026-01-05T09:00:00.000Z",
            requests: { ...REST } as Record<string, number>,
            left_out: {},
          },
          graphql: {
            at: "2026-01-05T10:00:00.000Z",
            requests: { ...GRAPHQL } as Record<string, number>,
            left_out: {},
          },
          search: {
            at: "2026-01-05T11:03:00.000Z",
            requests: {} as Record<string, number>,
            left_out: {},
          },
        },
      },
      unjudged: {
        "app-1": { rest: { at: "2026-01-05T09:00:00.000Z", requests: { other: 9 }, left_out: {} } },
      },
    },
    events: {
      installations: {
        A: {
          limits: { rest: 15000, graphql: 10000, search: 30, source: "GET /rate_limit" },
          rest: {
            open: 1600,
            open_in_all: 1650,
            events: structuredClone(EVENTS) as Record<string, Count>,
            counts: {
              merge_window_refresh: counted(0),
              merge_window_evaluator: counted(150),
              ...fileLists(0, 0, 0),
            } as Record<string, Count>,
            off: {} as Record<string, string>,
          },
          graphql: {
            open: 1600,
            open_in_all: 1650,
            events: structuredClone(EVENTS) as Record<string, Count>,
            counts: {
              merge_window_refresh: counted(40),
              merge_window_evaluator: counted(0),
            } as Record<string, Count>,
            off: {} as Record<string, string>,
          },
        },
      },
      measured: {} as Record<string, unknown>,
      changed: {} as Record<string, unknown>,
      by_hand: {} as Record<string, unknown>,
    },
    prices: Object.fromEntries(
      ["merge_state", "merge_window", "merge_window_list", "merge_bot"].map((caller) => [
        caller,
        {
          points: caller === "merge_window_list" ? 2 : 1,
          query: "its dearest query",
          source: "a dry run",
        },
      ])
    ) as Record<string, unknown>,
    bounds: [
      {
        caller: "results",
        budget: "rest",
        kind: "fixed",
        requests: 60,
        source: "the comparisons' own limit",
      },
      {
        caller: "merge_state",
        budget: "graphql",
        kind: "ceiling",
        requests: 900,
        source: "QuerySpacing",
      },
      {
        row: "merge_window_evaluator",
        budget: "rest",
        kind: "ceiling",
        requests: 480,
        source: "PostsPerHour",
      },
    ] as Record<string, unknown>[],
    lines: linesLog(),
    census: censusLog(),
  };
}

type Inputs = ReturnType<typeof inputs>;

function written(given: Inputs, into = directory()): { args: string[]; ratio: string } {
  const args = Object.entries(given).flatMap(([name, content]) => {
    const path = join(into, name);
    writeFileSync(path, typeof content === "string" ? content : JSON.stringify(content));
    return [`--${name}`, path];
  });
  return { args, ratio: join(into, "ratio.json") };
}

async function table(
  change: (given: Inputs) => void = () => {},
  more: string[] = []
): Promise<Run & { ratio: string }> {
  const given = inputs();
  change(given);
  const { args, ratio } = written(given);
  return { ...(await run(["table", ...args, "--take-ratio", ratio, ...more])), ratio };
}

function row(stdout: string, installation: string, budget: string, name: string): string[] {
  const section = stdout
    .split("\n### ")
    .find((part) => part.replace(/^### /, "").startsWith(`${installation}, ${budget}`));
  const found = section?.split("\n").find((line) => line.split("|")[2]?.trim() === name);
  if (found === undefined)
    throw new Error(`no row ${name} for ${installation} ${budget} in\n${stdout}`);
  return found
    .split("|")
    .slice(1, -1)
    .map((cell) => cell.trim());
}

describe("the table", () => {
  test("has every census row and the shares of each budget", async () => {
    const { code, stdout, stderr } = await table();
    expect(stderr).toBe("");
    for (const name of Object.keys(CENSUS_ROWS)) expect(stdout).toContain(name);
    expect(row(stdout, "A", "REST", "api").slice(0, 4)).toEqual(["api", "api", "7", "70"]);
    expect(row(stdout, "A", "GraphQL", "merge_state").slice(0, 5)).toEqual([
      "merge_state",
      "merge_state",
      "80",
      "900",
      "900",
    ]);
    expect(row(stdout, "A", "REST", "merge_state").slice(2, 4)).toEqual(["20", "200"]);
    expect(row(stdout, "A", "REST", "merge_window_evaluator").slice(2, 4)).toEqual(["150", "480"]);
    expect(row(stdout, "A", "REST", "results_v1, results_v2").slice(2, 4)).toEqual(["3", "60"]);
    expect(stdout).toContain("2026-01-05T09:00:00.000Z");
    expect(stdout).toContain("app-1");
    expect(stdout).toMatch(/of 15,000: [0-9.]+%, under 50%, (under|not under) 40%/);
    expect(code).toBe(1);
    expect(stdout).toMatch(/of 10,000: [0-9.]+%, not under 50%, not under 40%/);
  });

  test("takes a timed row's passes once and an event's ten times", async () => {
    const { stdout } = await table((given) => {
      given.hour.installations.A.rest.requests.delivery_reconcile = 60;
      given.events.installations.A.rest.events.reconcile_heads = counted(70);
      given.events.installations.A.rest.events.parent_passes = counted(12, { most: 24 });
    });
    expect(row(stdout, "A", "REST", "delivery_reconcile").slice(2, 4)).toEqual(["70", "700"]);
    expect(row(stdout, "A", "REST", "parent_pull_requests").slice(2, 4)).toEqual(["24", "480"]);
    expect(
      row(
        stdout,
        "A",
        "REST",
        "github_intake (TestAPushsIntakeCallsAtTenTimes/to_a_pull_request)"
      ).slice(2, 4)
    ).toEqual(["30", "300"]);
  });

  test("counts a row that reads every repository at their open pull requests together", async () => {
    const { stdout } = await table((given) => {
      given.events.installations.A.rest.open_in_all = 2800;
      const larger = MEASURED.filter(({ caller }) => caller === "parent_pull_requests");
      given.lines += `\n${linesLog(
        larger.map((line) => ({ ...line, rest: [7, 70] })),
        2824
      )}`;
    });
    expect(row(stdout, "A", "REST", "parent_pull_requests").slice(2, 4)).toEqual(["84", "840"]);
    expect(row(stdout, "A", "GraphQL", "merge_window_list")[2]).toBe("180");
    expect(stdout).toContain("1,600 open pull requests in the largest repository and 2,800 in all");
  });

  test("fails where no line of a row holds as many open pull requests as it reads", async () => {
    const all = await table((given) => {
      given.events.installations.A.rest.open_in_all = 2800;
    });
    expect(all.code).toBe(2);
    expect(all.stderr).toContain("counted 1707 open pull requests, under the 2800");
    const largest = await table((given) => {
      Object.assign(given.events.installations.A.graphql, { open: 1800, open_in_all: 1800 });
    });
    expect(largest.code).toBe(2);
    expect(largest.stderr).toContain("counted 1707 open pull requests, under the 1800");
  });

  test("says in a measured row where the count of its events was read", async () => {
    const { stdout } = await table((given) => {
      given.events.installations.A.rest.events.pull_request_pushes_without_issue = counted(11, {
        source: "the pushes to pull requests that name no issue",
      });
    });
    const intake = "github_intake (TestAPushsIntakeCallsAtTenTimes/to_a_pull_request)";
    expect(row(stdout, "A", "REST", intake).at(-1)).toContain(
      "10 x 11 pull_request_pushes_without_issue (the pushes to pull requests that name no issue) x 1 calls"
    );
  });

  test("keeps the file lists after a base move out of the events' ten times and out of the ratio", async () => {
    const { stdout } = await table((given) => {
      given.hour.installations.A.rest.requests.merge_window = 825;
      Object.assign(given.events.installations.A.rest.counts, fileLists(12, 278, 135));
    });
    const cells = (name: string) => row(stdout, "A", "REST", name).slice(2, 4);
    expect(cells("merge_window_files_aged")).toEqual(["12", "240"]);
    expect(cells("merge_window_files_after_base_move")).toEqual(["278", "360"]);
    expect(cells("merge_window_files_by_event")).toEqual(["135", "1,350"]);
    const pass = row(stdout, "A", "REST", `merge_window_pass (${COMPLETE_READ})`);
    expect(pass.slice(2, 4)).toEqual(["250", "250"]);
    expect(pass.at(-1)).toContain("x ratio 1.25");
  });

  test("fails without a row of the file lists, and without the bound of one", async () => {
    const without = await table((given) => {
      delete given.events.installations.A.rest.counts.merge_window_files_after_base_move;
    });
    expect(without.code).toBe(2);
    expect(without.stderr).toContain("merge_window_files_after_base_move is missing");
    const unbounded = await table((given) => {
      given.events.installations.A.rest.counts.merge_window_files_after_base_move = counted(278, {
        caller: "merge_window",
      });
    });
    expect(unbounded.code).toBe(2);
    expect(unbounded.stderr).toContain("merge_window_files_after_base_move has no most");
  });

  test("fails and names a census row that it has no rule for, and a rule with no census row", async () => {
    const added = await table((given) => {
      given.census = censusLog({ ...CENSUS_ROWS, a_new_row: ["a_new_caller"] });
    });
    expect(added).toMatchObject({ code: 2, stdout: "" });
    expect(added.stderr).toContain("a_new_row");
    const gone = await table((given) => {
      const { webhook_redelivery: _, ...left } = CENSUS_ROWS;
      given.census = censusLog(left);
    });
    expect(gone).toMatchObject({ code: 2, stdout: "" });
    expect(gone.stderr).toContain("webhook_redelivery");
  });

  test("takes a new census row from its bound or from a measurement that the events name", async () => {
    const { stdout, stderr } = await table((given) => {
      given.census = censusLog({ ...CENSUS_ROWS, a_new_row: ["a_new_caller"], needs: ["needs"] });
      given.lines = linesLog([
        ...MEASURED,
        { test: "TestNew", caller: "a_new_caller", unit: "event", rest: [3, 4], graphql: [0, 0] },
      ]);
      given.events.measured = {
        a_new_row: [
          { test: "TestNew", caller: "a_new_caller", unit: "event", times: "base_pushes" },
        ],
      };
      given.bounds.push({
        caller: "needs",
        budget: "rest",
        kind: "fixed",
        requests: 680,
        source: "its limit",
      });
    });
    expect(stderr).toBe("");
    expect(row(stdout, "A", "REST", "a_new_row").slice(2, 4)).toEqual(["15", "200"]);
    expect(row(stdout, "A", "REST", "needs").slice(2, 4)).toEqual(["0", "680"]);
  });

  test("fails and names a row whose test printed no line, did not pass or has the wrong sizes", async () => {
    const missing = await table((given) => {
      given.lines = linesLog(MEASURED.filter(({ caller }) => caller !== "parent_pull_requests"));
    });
    expect(missing.code).toBe(2);
    expect(missing.stderr).toContain("parent_pull_requests");
    expect(missing.stderr).toContain("TestTheParentPullRequestReadCallsAtTenTimes");
    const failed = await table((given) => {
      given.lines = given.lines.replace(
        "--- PASS: TestMergeStateCallsAtTenTimes",
        "--- FAIL: TestMergeStateCallsAtTenTimes"
      );
    });
    expect(failed.code).toBe(2);
    expect(failed.stderr).toContain("TestMergeStateCallsAtTenTimes");
    const small = await table((given) => {
      given.events.installations.A.rest.open = 1708;
    });
    expect(small.code).toBe(2);
    expect(small.stderr).toContain("1708");
  });

  test("fails and names an event, an own count, a price or a source that is missing", async () => {
    const event = await table((given) => {
      delete given.events.installations.A.graphql.events.base_pushes;
    });
    expect(event).toMatchObject({ code: 2 });
    expect(event.stderr).toContain("base_pushes");
    const own = await table((given) => {
      delete given.events.installations.A.rest.counts.merge_window_evaluator;
    });
    expect(own).toMatchObject({ code: 2 });
    expect(own.stderr).toContain("merge_window_evaluator");
    const price = await table((given) => {
      delete given.prices.merge_bot;
    });
    expect(price).toMatchObject({ code: 2 });
    expect(price.stderr).toContain("merge_bot");
    const source = await table((given) => {
      given.events.installations.A.rest.events.base_pushes = { count: 5 } as Count;
    });
    expect(source).toMatchObject({ code: 2 });
    expect(source.stderr).toContain("base_pushes.source");
  });

  test("counts a caller that the census lacks, and fails when a deleted caller comes back", async () => {
    const { code, stdout } = await table((given) => {
      given.hour.installations.A.rest.requests.ci_reconcile = 4700;
    });
    expect(row(stdout, "A", "REST", "not in the census").slice(0, 4)).toEqual([
      "ci_reconcile",
      "not in the census",
      "4,700",
      "47,000",
    ]);
    expect(stdout).toMatch(/of 15,000: 3[0-9]{2}\.[0-9]%, not under 50%/);
    expect(code).toBe(1);
  });

  test("takes the count of a row that the census lacks under the caller that the count names", async () => {
    const { stdout } = await table((given) => {
      given.events.installations.A.graphql.counts.merge_window_start_read = counted(85, {
        most: 850,
        caller: "merge_window",
      });
      given.hour.installations.A.graphql.requests.merge_window = 40 + 85 + 2200;
    });
    expect(row(stdout, "A", "GraphQL", "merge_window_start_read").slice(0, 4)).toEqual([
      "merge_window",
      "merge_window_start_read",
      "85",
      "850",
    ]);
    expect(row(stdout, "A", "GraphQL", "merge_window_list")[3]).toBe("3,420");
    expect(stdout).not.toContain("not in the census");
    const mistyped = await table((given) => {
      given.events.installations.A.graphql.counts.merge_window_refreshes = counted(40);
    });
    expect(mistyped).toMatchObject({ code: 2 });
    expect(mistyped.stderr).toContain("merge_window_refreshes");
  });

  test("counts the first questions about mergeable once, by their own count", async () => {
    const { stdout, stderr } = await table((given) => {
      given.events.installations.A.rest.counts.merge_window_mergeable = counted(39);
    });
    expect(stderr).toBe("");
    expect(row(stdout, "A", "REST", "merge_window_mergeable").slice(0, 4)).toEqual([
      "merge_window_mergeable",
      "merge_window_mergeable",
      "39",
      "390",
    ]);
    expect(stdout.match(/\| merge_window_mergeable \| merge_window_mergeable \|/g)).toHaveLength(2);
  });

  test("takes the own count of a census row that is new", async () => {
    const { stdout, stderr } = await table((given) => {
      given.census = censusLog({ ...CENSUS_ROWS, a_new_row: ["a_new_caller"] });
      given.events.installations.A.rest.counts.a_new_row = counted(39);
    });
    expect(stderr).toBe("");
    expect(row(stdout, "A", "REST", "a_new_row").slice(0, 4)).toEqual([
      "a_new_caller",
      "a_new_row",
      "39",
      "390",
    ]);
    expect(row(stdout, "A", "GraphQL", "a_new_row").slice(2, 4)).toEqual(["0", "0"]);
  });

  test("names the setting of a row that production turns off, and counts nothing for it", async () => {
    const { stdout } = await table((given) => {
      given.hour.installations.A.graphql.requests.merge_bot = 0;
      given.events.installations.A.graphql.off = {
        merge_bot_open_pull_requests: "DISPATCH_MERGE_BOT_MODES",
      };
    });
    const [, , today, ten, , how] = row(stdout, "A", "GraphQL", "merge_bot_open_pull_requests");
    expect([today, ten]).toEqual(["0", "0"]);
    expect(how).toContain("DISPATCH_MERGE_BOT_MODES");
  });

  test("gives the total without the recovery's row, and leaves the backfill's row out of the total", async () => {
    const { stdout } = await table((given) => {
      given.bounds.push(
        {
          caller: "loss_recovery",
          budget: "rest",
          kind: "fixed",
          requests: 1700,
          source: "17 passes of 100",
          total: "with and without",
        },
        {
          caller: "ci_backfill",
          budget: "rest",
          kind: "fixed",
          requests: 6000,
          source: "its allowance",
          total: "apart",
        }
      );
    });
    const total = Number(/Total ([0-9,]+) of 15,000/.exec(stdout)?.[1]?.replaceAll(",", ""));
    expect(stdout).toContain(
      `Without loss_recovery: ${(total - 1700).toLocaleString("en-US")} of 15,000`
    );
    expect(total).toBeLessThan(6000);
    expect(row(stdout, "A", "REST", "ci_backfill").at(-1)).toContain("not in the total");
  });

  test("judges the busiest minute of search", async () => {
    const none = await table();
    expect(none.stdout).toContain("no caller searches");
    const some = await table((given) => {
      given.hour.installations.A.search.requests = { proxy: 2 };
    });
    expect(some.stdout).toMatch(/Total 20 of 30: 66\.7%, not under 50%/);
  });
});

describe("the ratio", () => {
  test("raises the calls of a row to production's count, and two rows of one count share it", async () => {
    const { stdout, ratio } = await table();
    const measured = 10 * (4 + 18) + 11 * 80;
    const share = Math.max(1, (GRAPHQL.merge_window - 40) / measured);
    expect(
      JSON.parse(readFileSync(ratio, "utf8")).installations.A.graphql.merge_window
    ).toBeCloseTo(share);
    expect(row(stdout, "A", "GraphQL", "merge_window_list")[3]).toBe("1,710");
    const more = await table((given) => {
      given.hour.installations.A.graphql.requests.merge_window = 40 + 2 * measured;
    });
    expect(row(more.stdout, "A", "GraphQL", "merge_window_list")[3]).toBe("3,420");
    expect(
      row(
        more.stdout,
        "A",
        "GraphQL",
        "merge_window_pass (TestTheWindowsReadinessReadCallsAtTenTimes)"
      )[3]
    ).toBe("17,600");
  });

  test("is each caller's own where production counts the two apart", async () => {
    const { stdout } = await table((given) => {
      Object.assign(given.hour.installations.A.graphql.requests, {
        merge_window: 40 + 10 * 4 + 11 * 80,
        merge_window_list: 360,
      });
    });
    expect(row(stdout, "A", "GraphQL", "merge_window_list")[3]).toBe("3,420");
    expect(
      row(
        stdout,
        "A",
        "GraphQL",
        "merge_window_pass (TestTheWindowsReadinessReadCallsAtTenTimes)"
      )[3]
    ).toBe("8,800");
  });

  test("is kept when a run takes it back, though production asks for more", async () => {
    const first = await table();
    const given = inputs();
    given.hour.installations.A.graphql.requests.merge_window = 9000;
    const { args } = written(given);
    const kept = await run(["table", ...args, "--keep-ratio", first.ratio]);
    expect(kept.stderr).toBe("");
    expect(row(kept.stdout, "A", "GraphQL", "merge_window_list")[3]).toBe("1,710");
  });

  test("lets a kept run double a row whose test doubles", async () => {
    const first = await table();
    const given = inputs();
    given.lines = linesLog(
      MEASURED.map((line) =>
        line.caller === "delivery_reconcile"
          ? { ...line, rest: [2 * line.rest[0], 2 * line.rest[1]] as const }
          : line
      )
    );
    const { args } = written(given);
    const kept = await run(["table", ...args, "--keep-ratio", first.ratio]);
    expect(row(kept.stdout, "A", "REST", "delivery_reconcile")[3]).toBe("1,200");
  });

  test("must be taken or kept, not neither and not both", async () => {
    const { args, ratio } = written(inputs());
    for (const mode of [[], ["--take-ratio", ratio, "--keep-ratio", ratio]]) {
      const { code, stdout, stderr } = await run(["table", ...args, ...mode]);
      expect({ code, stdout }).toEqual({ code: 2, stdout: "" });
      expect(stderr).toContain("--take-ratio");
      expect(stderr).toContain("--keep-ratio");
    }
  });
});

describe("a caller that a cut changed", () => {
  const IMPORT = "TestAnImportsCallsAtTenTimes";
  const per = (name: string, rest: number): Measured => ({
    test: `${IMPORT}/${name}`,
    caller: "architecture_import",
    unit: "event",
    rest: [rest, rest],
    graphql: [0, 0],
    open: 0,
  });

  function history() {
    const repo = directory();
    const git = (...args: string[]) => {
      const done = spawnSync(
        "git",
        ["-C", repo, "-c", "user.name=a", "-c", "user.email=a@example.com", ...args],
        { encoding: "utf8" }
      );
      if (done.status !== 0) throw new Error(done.stderr);
      return done.stdout.trim();
    };
    git("init", "--quiet");
    git("commit", "--quiet", "--allow-empty", "-m", "the cut");
    const cut = git("rev-parse", "HEAD");
    git("commit", "--quiet", "--allow-empty", "-m", "the head");
    const elsewhere = git("commit-tree", `${cut}^{tree}`, "-m", "another history");
    return { cut, elsewhere, options: ["--head", git("rev-parse", "HEAD"), "--repo", repo] };
  }

  function cutImport(given: Inputs, commit: string) {
    const { rest } = given.events.installations.A;
    given.hour.installations.A.rest.requests.architecture_import = 285;
    given.events.changed = { architecture_import: { rest: { commit, why: "free lists" } } };
    rest.counts.architecture_import = counted(3);
    rest.events.pushes_without_a_changed_note = counted(20);
    rest.events.pushes_with_changed_notes = counted(3);
    rest.events.changed_notes = counted(71);
    given.lines = linesLog([
      ...MEASURED,
      per("a_push_that_changes_no_note", 0),
      per("the_lists_of_a_push_that_changes_notes", 2),
      per("a_changed_note", 1),
    ]);
  }

  test("takes the calls of its tests at the hour's events, beside production's count", async () => {
    const { cut, options } = history();
    const { stdout, stderr } = await table((given) => cutImport(given, cut), options);
    expect(stderr).toBe("");
    const rows = (name: string) =>
      row(stdout, "A", "REST", `architecture_push (${IMPORT}/${name})`).slice(2, 4);
    expect(rows("a_push_that_changes_no_note")).toEqual(["0", "0"]);
    expect(rows("the_lists_of_a_push_that_changes_notes")).toEqual(["6", "60"]);
    expect(rows("a_changed_note")).toEqual(["71", "710"]);
    expect(row(stdout, "A", "REST", "architecture_import").slice(2, 4)).toEqual(["3", "30"]);
    expect(stdout).toContain(`| architecture_import | ${cut} | 285 | 80 | free lists |`);
  });

  test("fails without a line, an own count or a bound for each row", async () => {
    const { cut, options } = history();
    const uncounted = await table((given) => {
      cutImport(given, cut);
      delete given.events.installations.A.rest.counts.architecture_import;
    }, options);
    expect(uncounted.code).toBe(2);
    expect(uncounted.stderr).toContain("its row architecture_import has no line of a test");
    const unmeasured = await table((given) => {
      cutImport(given, cut);
      given.lines = linesLog();
    }, options);
    expect(unmeasured.code).toBe(2);
    expect(unmeasured.stderr).toContain(IMPORT);
    const bare = await table((given) => {
      given.events.changed = { proxy: { rest: { commit: cut, why: "stored answers" } } };
    }, options);
    expect(bare.code).toBe(2);
    expect(bare.stderr).toContain("proxy");
  });

  test("fails for a commit that is not in the head's history", async () => {
    const { cut, elsewhere, options } = history();
    const strange = await table((given) => cutImport(given, elsewhere), options);
    expect(strange.code).toBe(2);
    expect(strange.stderr).toContain(elsewhere);
    const headless = await table((given) => cutImport(given, cut));
    expect(headless.code).toBe(2);
    expect(headless.stderr).toContain("--head");
  });

  test("prints a count by hand beside its row and leaves it out of the total", async () => {
    const plain = await table();
    const { stdout } = await table((given) => {
      given.events.by_hand = { merge_window_list: { graphql: { count: 560, source: "cut 3" } } };
    });
    expect(row(stdout, "A", "GraphQL", "merge_window_list").at(-1)).toContain(
      "by hand 560, not in the total: cut 3"
    );
    const totals = (said: string) => said.split("\n").filter((line) => line.startsWith("Total"));
    expect(totals(stdout)).toEqual(totals(plain.stdout));
  });
});

describe("the hour", () => {
  let server: ReturnType<typeof Bun.serve> | undefined;
  afterEach(async () => {
    await server?.stop(true);
    server = undefined;
  });

  const from = Date.parse("2026-01-05T00:00:00Z") / 1000;
  const HOUR = 3600;

  type Sent = {
    at: number;
    caller: string;
    status?: number;
    resource?: string;
    api?: "rest" | "graphql";
    credential?: string;
    installation?: string;
  };

  function receipts(process: string, sent: Sent[], ends: "close" | "checkpoint" = "checkpoint") {
    const records: Record<string, unknown>[] = [];
    const add = (kind: string, at: number, more: Record<string, unknown> = {}) =>
      records.push({
        schema: "github-native-cost-receipt/v1",
        program: "dispatch",
        process,
        instance: `${process}-1`,
        revision: "a-build",
        sequence: records.length + 1,
        kind,
        at: new Date((from + at) * 1000).toISOString(),
        ...more,
      });
    add("open", -10, { open: 0 });
    const checkpoints: { at: number; caller?: undefined }[] = Array.from(
      { length: 24 },
      (_, hour) => ({ at: hour * HOUR + 1800 })
    );
    for (const each of [...checkpoints, ...sent].sort((one, other) => one.at - other.at)) {
      if (each.caller === undefined) {
        add("checkpoint", each.at, { open: 0 });
        continue;
      }
      const { at, caller, status, resource, api = "rest", credential = "installation" } = each;
      const attempt = records.length + 1;
      const installation =
        credential === "installation" ? { installation: each.installation ?? "11" } : {};
      add("attempt", at, { attempt, caller, credential, api, ...installation });
      if (status === undefined) add("unanswered", at + 1, { attempt, outcome: "timeout" });
      else add("answer", at + 1, { attempt, status, ...(resource ? { resource } : {}) });
    }
    add(ends, ends === "close" ? 23 * HOUR + 1900 : 24 * HOUR, { open: 0 });
    return records;
  }

  function file(records: Record<string, unknown>[]): string {
    const path = join(directory(), "receipts.jsonl");
    writeFileSync(path, records.map((record) => JSON.stringify(record)).join("\n"));
    return path;
  }

  function argv(files: string[], out: string, more: string[] = []) {
    return [
      "hour",
      ...files.flatMap((path) => ["--receipts", path]),
      "--installation",
      "A=11",
      "--from",
      "2026-01-05T00:00:00Z",
      "--to",
      "2026-01-06T00:00:00Z",
      "--leaves",
      "ci_reconcile",
      "--out",
      out,
      ...more,
    ];
  }

  const many = (times: number, sent: Sent): Sent[] =>
    Array.from({ length: times }, (_, place) => ({ ...sent, at: sent.at + place }));
  const core = { status: 200, resource: "core" };
  const graphql = { status: 200, resource: "graphql", api: "graphql" as const };

  test("sums what GitHub charged over every process, for each budget", async () => {
    const one = receipts("one", [
      ...many(9, { at: 3 * HOUR, caller: "ci_reconcile", ...core }),
      ...many(4, { at: 9 * HOUR, caller: "merge_window", ...core }),
      ...many(8, { at: 5 * HOUR, caller: "merge_window", status: 304, resource: "core" }),
      { at: 9 * HOUR + 60, caller: "merge_window" },
      { at: 9 * HOUR + 70, caller: "merge_window", api: "graphql" },
      { at: 9 * HOUR + 200, caller: "rate_reading", ...core },
      { at: 9 * HOUR + 201, caller: "rate_reading", ...core },
      { at: 9 * HOUR + 230, caller: "rate_reading", ...core },
      { at: 9 * HOUR + 231, caller: "rate_reading", ...core },
      { at: 9 * HOUR + 500, caller: "rate_reading", status: 304, resource: "core" },
      { at: 9 * HOUR + 501, caller: "rate_reading", ...core },
      ...many(3, { at: 5 * HOUR, caller: "webhook_redelivery", status: 202, credential: "app" }),
    ]);
    const two = receipts("two", [
      ...many(2, { at: 9 * HOUR, caller: "api", ...core }),
      ...many(7, {
        at: 14 * HOUR,
        caller: "merge_state",
        api: "graphql",
        status: 200,
        resource: "graphql",
      }),
      ...many(3, { at: HOUR + 60, caller: "proxy", status: 200, resource: "search" }),
    ]);
    const out = join(directory(), "hour.json");
    const again = file(one.slice(3, 9));
    const { code, stderr } = await run(argv([file(one), file(two), again], out));
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const hour = JSON.parse(readFileSync(out, "utf8"));
    expect(hour.installations.A).toEqual({
      rest: {
        at: "2026-01-05T09:00:00.000Z",
        requests: { merge_window: 6, rate_reading: 2, api: 2 },
        left_out: {},
      },
      graphql: { at: "2026-01-05T14:00:00.000Z", requests: { merge_state: 7 }, left_out: {} },
      search: { at: "2026-01-05T01:01:00.000Z", requests: { proxy: 3 }, left_out: {} },
    });
    expect(hour.unjudged.app.rest).toEqual({
      at: "2026-01-05T05:00:00.000Z",
      requests: { webhook_redelivery: 3 },
      left_out: {},
    });
    expect(hour.build).toBe("a-build");
    expect(hour.unclosed).toEqual([]);
  });

  test("fails where receipts are missing, and names a process that ended without a close", async () => {
    const sent = many(3, { at: 9 * HOUR, caller: "api", ...core });
    const whole = receipts("one", sent);
    const out = join(directory(), "hour.json");
    const said = async (records: Record<string, unknown>[]) =>
      await run(argv([file(records)], out));
    const gap = await said(whole.filter((_, place) => place !== 12));
    expect(gap.code).toBe(2);
    expect(gap.stderr).toContain("the receipts of one lack 1 records");
    const late = await said(whole.slice(5));
    expect(late.code).toBe(2);
    expect(late.stderr).toContain("begin with record 6");
    const short = await said(whole.slice(0, 8));
    expect(short.code).toBe(2);
    expect(short.stderr).toContain("hold nothing in");
    const files = [file(whole), file(receipts("two", sent).slice(0, 8))];
    expect((await run(argv(files, out))).code).toBe(0);
    expect(JSON.parse(readFileSync(out, "utf8")).unclosed).toEqual([
      "two 2026-01-05T06:30:00.000Z",
    ]);
    const closed = [file(whole), file(receipts("two", sent, "close"))];
    expect((await run(argv(closed, out))).code).toBe(0);
    expect(JSON.parse(readFileSync(out, "utf8")).unclosed).toEqual([]);
  });

  test("fails for an installation with no name, a short range and no receipts", async () => {
    const out = join(directory(), "hour.json");
    const path = file(receipts("one", [{ at: 9, caller: "api", ...core, installation: "12" }]));
    const unnamed = await run(argv([path], out));
    expect(unnamed.code).toBe(2);
    expect(unnamed.stderr).toContain("12");
    const short = await run(
      argv([path], out).map((word) =>
        word === "2026-01-06T00:00:00Z" ? "2026-01-05T23:00:00Z" : word
      )
    );
    expect(short.code).toBe(2);
    expect(short.stderr).toContain("24 hours");
    const none = await run(argv([], out));
    expect(none.code).toBe(2);
    expect(none.stderr).toContain("--receipts");
  });

  test("takes the hours that it is told to", async () => {
    const out = join(directory(), "hour.json");
    const path = file(
      receipts("one", [
        ...many(9, { at: 3 * HOUR, caller: "api", ...core }),
        ...many(4, { at: 9 * HOUR, caller: "merge_bot", ...core }),
        ...many(5, { at: 3 * HOUR, caller: "merge_state", ...graphql }),
        ...many(2, { at: 8 * HOUR, caller: "merge_window", ...graphql }),
      ])
    );
    const hours = [
      "--rest-hour",
      "A=2026-01-05T09:00:00Z",
      "--graphql-hour",
      "A=2026-01-05T08:00:00Z",
    ];
    const taken = await run(argv([path], out, hours));
    expect(taken).toEqual({ code: 0, stdout: "", stderr: "" });
    const { rest, graphql: points } = JSON.parse(readFileSync(out, "utf8")).installations.A;
    expect(rest).toEqual({
      at: "2026-01-05T09:00:00.000Z",
      requests: { merge_bot: 4 },
      left_out: {},
    });
    expect([points.at, points.requests]).toEqual(["2026-01-05T08:00:00.000Z", { merge_window: 2 }]);
    for (const option of ["--rest-hour", "--graphql-hour"])
      for (const given of ["B=2026-01-05T09:00:00Z", "A=2026-01-06T00:00:00Z", "A=09:00", "A"]) {
        const wrong = await run(argv([path], out, [option, given]));
        expect(wrong.code).toBe(2);
        expect(wrong.stderr).toContain(`${option} ${given}`);
      }
  });

  test("keeps the metric's count of the same hour beside the receipts", async () => {
    const asked: string[] = [];
    const series = (installation: string, caller: string, sent: number) => ({
      metric: { installation, resource: "core", caller },
      values: [[from + 10 * HOUR, String(sent)]],
    });
    let result: unknown = [series("11", "api", 5), series("app-7", "webhook_redelivery", 90)];
    server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        asked.push(new URLSearchParams(await request.text()).get("query") ?? "");
        return Response.json({ status: "success", data: { resultType: "matrix", result } });
      },
    });
    const out = join(directory(), "hour.json");
    const sent = [
      ...many(6, { at: 9 * HOUR, caller: "api", ...core }),
      { at: 9 * HOUR, caller: "merge_bot", ...core, credential: "app" },
    ];
    const endpoint = `http://127.0.0.1:${server.port}`;
    const given = argv([file(receipts("one", sent))], out, [
      "--metrics-endpoint",
      endpoint,
      "--project",
      "a-project",
    ]);
    const secret = await run(given);
    expect(secret.code).toBe(2);
    expect(secret.stderr).toContain("METRICS_ACCESS_TOKEN");
    expect((await run(given, { METRICS_ACCESS_TOKEN: "a-token" })).code).toBe(0);
    const hour = JSON.parse(readFileSync(out, "utf8"));
    expect(hour.installations.A.rest.requests).toEqual({ api: 6 });
    expect(hour.installations.A.rest.metric).toEqual({ api: 5 });
    expect(hour.unjudged.app.rest.metric).toEqual({ webhook_redelivery: 90 });
    expect(asked[0]).toContain("envoy_dispatch_github_requests_total");
    const { stdout } = await table((inputs) => {
      Object.assign(inputs.hour.installations.A.rest, { metric: { api: 5 } });
    });
    expect(stdout).toContain("envoy_dispatch_github_requests_total 5.");
    result = null;
    expect((await run(given, { METRICS_ACCESS_TOKEN: "a-token" })).code).toBe(0);
    expect(JSON.parse(readFileSync(out, "utf8")).installations.A.rest.metric).toEqual({});
  });
});

test("a command that it does not know prints the usage", async () => {
  const { code, stderr } = await run(["count"]);
  expect(code).toBe(2);
  expect(stderr).toContain("github-budget.ts hour");
});
