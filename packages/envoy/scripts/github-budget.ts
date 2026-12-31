import { spawnSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

const USAGE = `Make the table of Dispatch's GitHub requests in one hour at ten times today's work.

  bun packages/envoy/scripts/github-budget.ts hour --receipts FILE [--receipts FILE ...] \\
    --installation NAME=ID [--installation NAME=ID ...] --from TIME --to TIME [--leaves CALLER ...] \\
    [--rest-hour NAME=TIME ...] [--graphql-hour NAME=TIME ...] \\
    [--metrics-endpoint URL --project ID [--match LABELS]] --out hour.json

    Reads the GitHub cost receipts of every Dispatch process (githubrate/native-cost.md), one JSON
    record a line. From Cloud Logging, jq -c '.[].jsonPayload' prints them so. A record that two
    files hold counts once. For each installation it takes the clock hour with the most REST
    requests, the one with the most GraphQL requests and the minute with the most search requests, of
    the callers that no --leaves names. --leaves names each caller that the head deletes. The range
    holds at least 24 hours. An answer of 304 and an answer of GET /rate_limit are left out, and a
    request without an answer counts as REST. It fails where a process's receipts have a gap.
    --rest-hour and --graphql-hour take another hour for that budget of an installation: the one with
    the largest sum at ten times, where that is not the one with the most requests.

    With --metrics-endpoint it also reads envoy_dispatch_github_requests_total from Managed
    Prometheus, with the access token in METRICS_ACCESS_TOKEN, for the same hours. The table prints
    that count beside the receipts and never uses it. --match adds label matchers to the metric,
    such as cluster="one".

  bun packages/envoy/scripts/github-budget.ts table --hour hour.json --events events.json \\
    --lines tests.log --census census.log --prices prices.json --bounds bounds.json \\
    (--take-ratio ratio.json | --keep-ratio ratio.json) [--head COMMIT [--repo DIRECTORY]]

    Prints the table in Markdown. It ends with 0 where each budget is under 50% of its limit, with 1
    where one is not, and with 2 where an input is missing or wrong.

    --lines is the output of go test -v for the tests that end in CallsAtTenTimes. A test whose calls
    do not go by the open pull requests prints one line, with "open": 0. --census is the
    output of go test -v for TestEveryGitHubCallerCountsUnderItsOwnKind.

    --events holds what the hours held, each count with the source that it was read from:
      {"installations": {"A": {
         "limits": {"rest": 15000, "graphql": 10000, "search": 30, "source": "..."},
         "rest": {"open": 1650, "open_in_all": 2700,
                  "events": {"base_pushes": {"count": 9, "source": "..."},
                             "window_passes": {"count": 10, "most": 30, "source": "..."}},
                  "counts": {"merge_window_evaluator": {"count": 174, "source": "..."},
                             "merge_window_start_read": {"caller": "merge_window", "count": 85, "most": 850,
                                                         "source": "..."}},
                  "off": {"merge_bot_open_pull_requests": "the setting's name"}},
         "graphql": {the same for the hour of GraphQL}}},
       "measured": {"a_census_row": [{"test": "TestX", "caller": "c", "unit": "event", "times": "base_pushes"}]}}
    "open" is the open pull requests of the installation's largest repository, and "open_in_all" those
    of all its repositories. A row that reads every repository in one pass is taken from the lines
    that hold "open_in_all", each other row from the lines that hold "open".
    "events" holds each event or pass that a measured row names, and any other to print beside them.
    An event is taken ten times. A pass is taken "most" times, or "count" times where it has no
    "most". "counts" holds production's own count of a row that shares its caller with others. It is
    taken ten times, or as "most" where it has one. A row that the census lacks names its "caller",
    which can be one that production does not have yet.
    "counts" of "rest" holds the merge window's file lists in three rows of the caller merge_window:
    merge_window_files_aged and merge_window_files_after_base_move, each with the bound in the code
    as its "most", and merge_window_files_by_event. The line of the complete read holds none of them.
    "measured" replaces the way that a census row is counted, for a caller that a change made new.
    "changed" names each caller that a cut changed since the build that production runs:
      {"architecture_import": {"rest": {"commit": "...", "why": "..."}}}
    Its rows take the calls of the tests at the hour's events, without the ratio. Each of them needs
    a line of a test, a count of its own of what the cut leaves, or a fixed bound. The commit must be
    in the history of --head, in the repository at --repo.
    "by_hand" holds the count of a row after a cut that the head does not have yet:
      {"merge_window_list": {"graphql": {"count": 560, "source": "..."}}}
    The table prints it beside the row and takes it into no total.

    --prices holds the highest cost of one query of each caller:
      {"merge_window": {"points": 6, "query": "...", "source": "..."}}

    --bounds holds the bounds in the code, for a "caller" or for a census "row":
      [{"caller": "merge_state", "budget": "graphql", "kind": "ceiling", "requests": 900, "source": "..."}]
    A "ceiling" replaces a higher count, "fixed" replaces every count. "installation" keeps it to
    one. "total" is "with and without" for a row that the total is also given without, and "apart"
    for a row that no total takes.

    The ratio of a caller is production's count over the count of the tests, at least 1. Its rows
    are multiplied by it. --take-ratio takes it and writes it: the tests and production run the same
    code. --keep-ratio reads it back: the tests run code that production does not run yet.
`;

class InputError extends Error {}

function fail(message: string): never {
  throw new InputError(message);
}

const BUDGETS = ["rest", "graphql", "search"] as const;
type Budget = (typeof BUDGETS)[number];
type HourlyBudget = Exclude<Budget, "search">;

const BUDGET_TITLES: Record<Budget, string> = {
  rest: "REST requests an hour",
  graphql: "GraphQL points an hour",
  search: "search requests a minute",
};

const METRIC = "envoy_dispatch_github_requests_total";
const BUDGET_OF_RESOURCE: Record<string, Budget> = {
  core: "rest",
  none: "rest",
  graphql: "graphql",
  search: "search",
};

const RECORDED_HOURS = 24;
const TIMES = 10;
const PASS_SHARE = 0.5;
const ROOM_SHARE = 0.4;

type Measurement = {
  test: string;
  caller: string;
  unit: "event" | "pass";
  times: string;
  ofCut?: boolean;
};

const COMPLETE_READ = "TestTheWindowsCompleteReadCallsAtTenTimes";
const RATE_READING = "rate_reading";

const MEASURED_ROWS: Record<string, readonly Measurement[]> = {
  merge_state: [
    {
      test: "TestMergeStateCallsAtTenTimes",
      caller: "merge_state",
      unit: "event",
      times: "base_pushes",
    },
  ],
  merge_window_pass: [
    { test: COMPLETE_READ, caller: "merge_window", unit: "pass", times: "window_passes" },
    {
      test: "TestTheWindowsReadinessReadCallsAtTenTimes",
      caller: "merge_window",
      unit: "pass",
      times: "readiness_sweeps",
    },
  ],
  merge_window_list: [
    { test: COMPLETE_READ, caller: "merge_window_list", unit: "pass", times: "window_passes" },
  ],
  github_intake: [
    {
      test: "TestAPushsIntakeCallsAtTenTimes/to_the_base",
      caller: "webhook_intake",
      unit: "event",
      times: "base_pushes",
    },
    {
      test: "TestAPushsIntakeCallsAtTenTimes/to_a_pull_request",
      caller: "webhook_intake",
      unit: "event",
      times: "pull_request_pushes_without_issue",
    },
  ],
  delivery_reconcile: [
    {
      test: "TestTheDeliveryReconcileCallsAtTenTimes",
      caller: "delivery_reconcile",
      unit: "event",
      times: "reconcile_heads",
    },
  ],
  parent_pull_requests: [
    {
      test: "TestTheParentPullRequestReadCallsAtTenTimes",
      caller: "parent_pull_requests",
      unit: "pass",
      times: "parent_passes",
    },
  ],
  merge_bot_open_pull_requests: [
    {
      test: "TestTheMergeBotsFirstSweepCallsAtTenTimes",
      caller: "merge_bot",
      unit: "event",
      times: "process_starts",
    },
  ],
};

/** The rows of a caller that a cut changed. They count where events.changed names the caller. */
const CUT_ROWS: Record<string, readonly Measurement[]> = {
  api: [
    {
      test: "TestTheShadowReportsCallsAtTenTimes",
      caller: "api",
      unit: "event",
      times: "shadow_report_hundreds_of_runs",
    },
  ],
  architecture_push: [
    {
      test: "TestAnImportsCallsAtTenTimes/a_push_that_changes_no_note",
      caller: "architecture_import",
      unit: "event",
      times: "pushes_without_a_changed_note",
    },
    {
      test: "TestAnImportsCallsAtTenTimes/the_lists_of_a_push_that_changes_notes",
      caller: "architecture_import",
      unit: "event",
      times: "pushes_with_changed_notes",
    },
    {
      test: "TestAnImportsCallsAtTenTimes/a_changed_note",
      caller: "architecture_import",
      unit: "event",
      times: "changed_notes",
    },
  ],
  merge_bot: [
    {
      test: "TestAHeadsOwnCICallsAtTenTimes",
      caller: "merge_bot",
      unit: "event",
      times: "own_ci_heads",
    },
  ],
  rate_reading: [
    {
      test: "TestARateReadingsCallsAtTenTimes/a_start",
      caller: RATE_READING,
      unit: "pass",
      times: "rate_reading_starts",
    },
    {
      test: "TestARateReadingsCallsAtTenTimes/a_pass",
      caller: RATE_READING,
      unit: "pass",
      times: "rate_reading_passes",
    },
  ],
  merge_bot_changes: [
    {
      test: "TestACheckBeforeAStagingCallsAtTenTimes",
      caller: "merge_bot",
      unit: "event",
      times: "staging_member_heads",
    },
  ],
};

export const CENSUS_ROWS: Readonly<Record<string, readonly string[]>> = {
  results_v1: ["results"],
  results_v2: ["results"],
  proxy: ["proxy"],
  api: ["api"],
  rate_reading: ["rate_reading"],
  merge_state: ["merge_state"],
  merge_window_pass: ["merge_window"],
  merge_window_list: ["merge_window", "merge_window_list"],
  merge_window_mergeable: ["merge_window_mergeable"],
  merge_window_refresh: ["merge_window"],
  merge_window_evaluator: ["merge_window"],
  github_intake: ["webhook_intake"],
  github_intake_ci_results: ["webhook_intake"],
  job_intake: ["webhook_intake"],
  architecture_import: ["architecture_import"],
  architecture_push: ["architecture_import"],
  delivery_reconcile: ["delivery_reconcile"],
  parent_pull_requests: ["parent_pull_requests"],
  ci_results_repair: ["ci_results_repair"],
  ci_repair: ["ci_repair"],
  webhook_redelivery: ["webhook_redelivery"],
  merge_group_cancel: ["merge_group_cancel"],
  merge_bot: ["merge_bot"],
  merge_bot_merge_group_runs: ["merge_bot"],
  merge_bot_changes: ["merge_bot"],
  merge_bot_failed_targets: ["merge_bot"],
  merge_bot_event_runs: ["merge_bot"],
  merge_bot_run_jobs: ["merge_bot"],
  merge_bot_branch_head: ["merge_bot"],
  merge_bot_commit: ["merge_bot"],
  merge_bot_open_pull_requests: ["merge_bot"],
  merge_bot_post_check: ["merge_bot"],
  merge_bot_squash_merge: ["merge_bot"],
  merge_bot_merge_stack: ["merge_bot"],
  merge_bot_stack_merge: ["merge_bot"],
  merge_bot_member_reviews: ["merge_bot"],
  merge_bot_issue_results: [],
  merge_bot_staging_readiness: [],
  merge_bot_results: [],
};

const SHARED_COUNT: Record<string, string> = { merge_window_list: "merge_window" };

const READS_EVERY_REPOSITORY: readonly string[] = ["parent_pull_requests"];

const BOUNDED_FILE_LISTS = ["merge_window_files_aged", "merge_window_files_after_base_move"];
const FILE_LISTS = [...BOUNDED_FILE_LISTS, "merge_window_files_by_event"];

type Fields = Record<string, unknown>;

function fields(value: unknown, where: string): Fields {
  if (typeof value !== "object" || value === null || Array.isArray(value))
    fail(`${where} is not an object`);
  return value as Fields;
}

function text(value: unknown, where: string): string {
  if (typeof value !== "string" || value.trim() === "") fail(`${where} is missing or is no text`);
  return value;
}

function count(value: unknown, where: string): number {
  if (typeof value !== "number" || !Number.isFinite(value) || value < 0)
    fail(`${where} is missing or is no count`);
  return value;
}

function mapped<T>(
  value: unknown,
  where: string,
  read: (value: unknown, where: string) => T
): Record<string, T> {
  return Object.fromEntries(
    Object.entries(value === undefined ? {} : fields(value, where)).map(([name, each]) => [
      name,
      read(each, `${where}.${name}`),
    ])
  );
}

function oneOf<T extends string>(value: unknown, where: string, allowed: readonly T[]): T {
  return (
    allowed.find((each) => each === value) ??
    fail(`${where} is ${JSON.stringify(value)}, want one of ${allowed.join(", ")}`)
  );
}

function readText(path: string): string {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    return fail(`${path} was not read: ${error instanceof Error ? error.message : String(error)}`);
  }
}

function readJson(path: string): unknown {
  try {
    return JSON.parse(readText(path));
  } catch (error) {
    if (error instanceof InputError) throw error;
    return fail(`${path} holds no JSON: ${error instanceof Error ? error.message : String(error)}`);
  }
}

type Peak = {
  at: string;
  requests: Record<string, number>;
  left_out: Record<string, number>;
  metric?: Record<string, number> | undefined;
};
type Hour = {
  build: string;
  from: string;
  to: string;
  leaves: string[];
  unclosed: string[];
  installations: Record<string, Record<Budget, Peak>>;
  unjudged: Record<string, Partial<Record<Budget, Peak>>>;
};

function peakOf(value: unknown, where: string): Peak {
  const peak = fields(value, where);
  return {
    at: text(peak.at, `${where}.at`),
    requests: mapped(peak.requests, `${where}.requests`, count),
    left_out: mapped(peak.left_out, `${where}.left_out`, count),
    metric: peak.metric === undefined ? undefined : mapped(peak.metric, `${where}.metric`, count),
  };
}

function texts(value: unknown, where: string): string[] {
  return Array.isArray(value) ? value.map((each, place) => text(each, `${where}.${place}`)) : [];
}

function hourOf(value: unknown): Hour {
  const hour = fields(value, "hour");
  return {
    build: text(hour.build, "hour.build"),
    from: text(hour.from, "hour.from"),
    to: text(hour.to, "hour.to"),
    leaves: texts(hour.leaves, "hour.leaves"),
    unclosed: texts(hour.unclosed, "hour.unclosed"),
    installations: mapped(hour.installations, "hour.installations", (each, where) => {
      const peaks = fields(each, where);
      return {
        rest: peakOf(peaks.rest, `${where}.rest`),
        graphql: peakOf(peaks.graphql, `${where}.graphql`),
        search: peakOf(peaks.search, `${where}.search`),
      };
    }),
    unjudged: mapped(hour.unjudged, "hour.unjudged", (each, where) => mapped(each, where, peakOf)),
  };
}

type Counted = {
  count: number;
  most: number | undefined;
  caller: string | undefined;
  source: string;
};
type Facts = {
  open: number;
  openInAll: number;
  events: Record<string, Counted>;
  counts: Record<string, Counted>;
  off: Record<string, string>;
};
type Events = {
  installations: Record<
    string,
    { limits: Record<Budget, number>; limitSource: string } & Record<HourlyBudget, Facts>
  >;
  measured: Record<string, Measurement[]>;
  changed: Changed;
  byHand: Record<string, Partial<Record<HourlyBudget, Counted>>>;
};
type Changed = Record<string, Partial<Record<HourlyBudget, { commit: string; why: string }>>>;

function countedOf(value: unknown, where: string): Counted {
  const counted = fields(value, where);
  return {
    count: count(counted.count, `${where}.count`),
    most: counted.most === undefined ? undefined : count(counted.most, `${where}.most`),
    caller: counted.caller === undefined ? undefined : text(counted.caller, `${where}.caller`),
    source: text(counted.source, `${where}.source`),
  };
}

function factsOf(value: unknown, where: string): Facts {
  const facts = fields(value, where);
  return {
    open: count(facts.open, `${where}.open`),
    openInAll: count(facts.open_in_all, `${where}.open_in_all`),
    events: mapped(facts.events, `${where}.events`, countedOf),
    counts: mapped(facts.counts, `${where}.counts`, countedOf),
    off: mapped(facts.off, `${where}.off`, text),
  };
}

function hourly<T>(
  value: unknown,
  where: string,
  of: (value: unknown, where: string) => T
): Partial<Record<HourlyBudget, T>> {
  const budgets = mapped(value, where, of);
  for (const budget of Object.keys(budgets)) oneOf(budget, where, ["rest", "graphql"]);
  return budgets;
}

function eventsOf(value: unknown): Events {
  const events = fields(value, "events");
  return {
    installations: mapped(events.installations, "events.installations", (each, where) => {
      const installation = fields(each, where);
      const limits = fields(installation.limits, `${where}.limits`);
      return {
        limits: {
          rest: count(limits.rest, `${where}.limits.rest`),
          graphql: count(limits.graphql, `${where}.limits.graphql`),
          search: count(limits.search, `${where}.limits.search`),
        },
        limitSource: text(limits.source, `${where}.limits.source`),
        rest: factsOf(installation.rest, `${where}.rest`),
        graphql: factsOf(installation.graphql, `${where}.graphql`),
      };
    }),
    measured: mapped(events.measured, "events.measured", (each, where) => {
      if (!Array.isArray(each) || each.length === 0)
        return fail(`${where} is no list of measurements`);
      return each.map((one, place) => {
        const measurement = fields(one, `${where}.${place}`);
        return {
          test: text(measurement.test, `${where}.${place}.test`),
          caller: text(measurement.caller, `${where}.${place}.caller`),
          unit: oneOf(measurement.unit, `${where}.${place}.unit`, ["event", "pass"]),
          times: text(measurement.times, `${where}.${place}.times`),
        };
      });
    }),
    changed: mapped(events.changed ?? {}, "events.changed", (each, where) =>
      hourly(each, where, (one, place) => {
        const change = fields(one, place);
        return {
          commit: text(change.commit, `${place}.commit`),
          why: text(change.why, `${place}.why`),
        };
      })
    ),
    byHand: mapped(events.by_hand ?? {}, "events.by_hand", (each, where) =>
      hourly(each, where, countedOf)
    ),
  };
}

type Price = { points: number; query: string; source: string };

function pricesOf(value: unknown): Record<string, Price> {
  return mapped(value, "prices", (each, where) => {
    const price = fields(each, where);
    return {
      points: count(price.points, `${where}.points`),
      query: text(price.query, `${where}.query`),
      source: text(price.source, `${where}.source`),
    };
  });
}

const IN_TOTAL = ["in", "with and without", "apart"] as const;
type InTotal = (typeof IN_TOTAL)[number];

type Bound = {
  of: "caller" | "row";
  name: string;
  budget: HourlyBudget;
  kind: "ceiling" | "fixed";
  requests: number;
  source: string;
  installation: string | undefined;
  total: InTotal;
};

function boundsOf(value: unknown): Bound[] {
  if (!Array.isArray(value)) return fail("bounds is no list");
  return value.map((each, place) => {
    const where = `bounds.${place}`;
    const bound = fields(each, where);
    if ((bound.caller === undefined) === (bound.row === undefined))
      return fail(`${where} names not one of "caller" and "row"`);
    const of = bound.caller === undefined ? "row" : "caller";
    return {
      of,
      name: text(bound[of], `${where}.${of}`),
      budget: oneOf(bound.budget, `${where}.budget`, ["rest", "graphql"]),
      kind: oneOf(bound.kind, `${where}.kind`, ["ceiling", "fixed"]),
      requests: count(bound.requests, `${where}.requests`),
      source: text(bound.source, `${where}.source`),
      installation:
        bound.installation === undefined
          ? undefined
          : text(bound.installation, `${where}.installation`),
      total: bound.total === undefined ? "in" : oneOf(bound.total, `${where}.total`, IN_TOTAL),
    };
  });
}

type Ratios = Record<string, Partial<Record<HourlyBudget, Record<string, number | null>>>>;

function ratiosOf(value: unknown): Ratios {
  return mapped(fields(value, "ratio").installations, "ratio.installations", (each, where) =>
    mapped(each, where, (budget, at) =>
      mapped(budget, at, (ratio, caller) => (ratio === null ? null : count(ratio, caller)))
    )
  );
}

const TEST_FRAME = /^=== (?:RUN|NAME|CONT|PAUSE)\s+(\S+)/;

function testOutput(log: string): { said: { test: string; line: string }[]; passed: Set<string> } {
  const said: { test: string; line: string }[] = [];
  const passed = new Set<string>();
  let running = "";
  for (const line of log.split("\n")) {
    const frame = TEST_FRAME.exec(line)?.[1];
    const pass = /^\s*--- PASS: (\S+)/.exec(line)?.[1];
    if (frame !== undefined) running = frame;
    else if (pass !== undefined) passed.add(pass);
    else said.push({ test: running, line });
  }
  return { said, passed };
}

type Calls = { open: number; rest: number; graphql: number };

function measurementsOf(
  log: string
): (
  measurement: Measurement,
  row: string,
  least: { open: number; of: string }
) => { today: Calls; tenTimes: Calls } {
  const { said, passed } = testOutput(log);
  const lines = said.flatMap(({ test, line }) => {
    const json = /(\{"caller":.*\})\s*$/.exec(line)?.[1];
    if (json === undefined) return [];
    let value: unknown;
    try {
      value = JSON.parse(json);
    } catch {
      return fail(`${test} printed a line that is no JSON: ${json}`);
    }
    const printed = fields(value, test);
    return [
      {
        test,
        caller: text(printed.caller, `${test}: caller`),
        unit: text(printed.unit, `${test}: unit`),
        calls: {
          open: count(printed.open, `${test}: open`),
          rest: count(printed.rest, `${test}: rest`),
          graphql: count(printed.graphql, `${test}: graphql`),
        },
      },
    ];
  });
  return ({ test, caller, unit }, row, least) => {
    const calls = lines
      .filter(
        (line) =>
          (line.test === test || line.test.startsWith(`${test}/`)) &&
          line.caller === caller &&
          line.unit === unit
      )
      .map((line) => line.calls)
      .sort((one, other) => one.open - other.open);
    const sizes = calls.flatMap((today) => {
      const tenTimes =
        today.open === 0 ? today : calls.find(({ open }) => open === TIMES * today.open);
      return tenTimes === undefined ? [] : [{ today, tenTimes }];
    });
    const largest = sizes.at(-1);
    const whole = sizes.reduce((lines, { today }) => lines + (today.open === 0 ? 1 : 2), 0);
    if (largest === undefined || calls.length !== whole) {
      return fail(
        `the census row ${row} needs two lines of ${test} for ${caller} by ${unit}, at N and ${TIMES} N open pull requests, or one that names 0; the log holds ${calls.length}: ${JSON.stringify(calls)}`
      );
    }
    const topLevel = test.split("/")[0] ?? test;
    if (!passed.has(topLevel))
      return fail(`${topLevel}, which counts the census row ${row}, did not pass in the log`);
    return (
      sizes.find(({ today }) => today.open === 0 || today.open >= least.open) ??
      fail(
        `${test} counted ${largest.today.open} open pull requests, under the ${least.open} of ${least.of}`
      )
    );
  };
}

function censusOf(log: string): Map<string, string[]> {
  const test = "TestEveryGitHubCallerCountsUnderItsOwnKind";
  const { said, passed } = testOutput(log);
  if (!passed.has(test)) fail(`${test} did not pass in the census log`);
  const rows = new Map<string, string[]>();
  for (const name of passed)
    if (name.startsWith(`${test}/`)) rows.set(name.slice(test.length + 1), []);
  for (const { test: name, line } of said) {
    const recorded = /the counter recorded map\[([^\]]*)\]/.exec(line)?.[1];
    if (recorded !== undefined)
      rows.set(
        name.slice(test.length + 1),
        recorded.split(" ").map((counted) => counted.slice(0, counted.lastIndexOf(":")))
      );
  }
  return rows;
}

type CensusRow = { row: string; caller: string; measurements: readonly Measurement[] };

function censusRows(
  census: Map<string, string[]>,
  { installations, measured, changed }: Events,
  bounds: readonly Bound[]
) {
  const gone = Object.keys(CENSUS_ROWS).filter((row) => !census.has(row));
  if (gone.length > 0) fail(`the census has no row ${gone.join(", ")}, which this script counts`);
  const unknown = Object.keys(measured).filter((row) => !census.has(row));
  if (unknown.length > 0)
    fail(`events.measured names ${unknown.join(", ")}, which is no row of the census`);
  const ownCounts = new Set(
    Object.values(installations).flatMap(({ rest, graphql }) =>
      Object.keys({ ...rest.counts, ...graphql.counts })
    )
  );
  const silent: string[] = [];
  const counted: CensusRow[] = [];
  for (const [row, callers] of census) {
    const cut = (CUT_ROWS[row] ?? [])
      .filter(({ caller }) => changed[caller] !== undefined)
      .map((each) => ({ ...each, ofCut: true }));
    const measurements = measured[row] ?? [...(MEASURED_ROWS[row] ?? []), ...cut];
    const bounded = bounds.some(
      ({ of, name, kind }) =>
        kind === "fixed" && (of === "row" ? name === row : callers.includes(name))
    );
    if (
      CENSUS_ROWS[row] === undefined &&
      measurements.length === 0 &&
      !bounded &&
      !ownCounts.has(row)
    )
      fail(
        `the census row ${row} has no line: no rule of this script, no entry in events.measured, no own count and no fixed bound counts it`
      );
    const uncounted = measurements.find(({ caller }) => !callers.includes(caller));
    if (uncounted !== undefined)
      fail(
        `the census row ${row} makes no request as ${uncounted.caller}, which ${uncounted.test} counts for it`
      );
    if (callers.length === 0) silent.push(row);
    for (const caller of new Set(
      measurements.length > 0 ? measurements.map((each) => each.caller) : callers
    ))
      counted.push({
        row,
        caller,
        measurements: measurements.filter((each) => each.caller === caller),
      });
  }
  return { counted, silent };
}

type Line = {
  caller: string;
  row: string;
  rows: string[];
  today: number;
  tenTimes: number;
  how: string;
  total: InTotal;
};

type Counting = {
  where: string;
  budget: HourlyBudget;
  requests: Record<string, number>;
  facts: Facts;
  rows: readonly CensusRow[];
  measure: ReturnType<typeof measurementsOf>;
  kept: Record<string, number | null> | undefined;
  changed: Changed;
  bounds: readonly Bound[];
};

function callerLines(
  caller: string,
  given: Counting
): {
  lines: Line[];
  ratio: number | null;
  change?: { caller: string; production: number; commit: string; why: string };
} {
  const { where, budget, facts, measure } = given;
  const apart = (each: string) =>
    SHARED_COUNT[each] === undefined || given.requests[each] !== undefined;
  const callers = [
    caller,
    ...Object.keys(SHARED_COUNT).filter((each) => SHARED_COUNT[each] === caller && !apart(each)),
  ];
  const rows = given.rows.filter((row) => callers.includes(row.caller));
  const production = callers.reduce((sum, each) => sum + (given.requests[each] ?? 0), 0);
  const lines: Line[] = [];
  const line = (
    of: CensusRow | { row: string; caller: string },
    more: Omit<Line, "caller" | "row" | "rows" | "total">,
    label = of.row
  ) => lines.push({ caller: of.caller, row: label, rows: [of.row], total: "in", ...more });

  let own = 0;
  let timed = false;
  let measuredToday = 0;
  const measured: { of: CensusRow; label: string; today: number; tenTimes: number; how: string }[] =
    [];
  const rest: string[] = [];
  const ownCount = (of: { row: string; caller: string }, counted: Counted) => {
    own += counted.count;
    line(of, {
      today: counted.count,
      tenTimes: counted.most ?? TIMES * counted.count,
      how: `${counted.most === undefined ? `${TIMES} x its own count` : "a figure of its own"}: ${counted.source}`,
    });
  };
  for (const [row, counted] of Object.entries(facts.counts))
    if (counted.caller !== undefined && callers.includes(counted.caller))
      ownCount({ row, caller: counted.caller }, counted);
  const change = given.changed[caller]?.[budget];
  for (const of of rows) {
    const setting = facts.off[of.row];
    const measurements = of.measurements.filter(({ ofCut }) => !ofCut || change !== undefined);
    const counted = facts.counts[of.row];
    if (setting !== undefined) {
      line(of, { today: 0, tenTimes: 0, how: `off by ${setting}` });
    } else if (measurements.length > 0) {
      for (const measurement of measurements) {
        const times =
          facts.events[measurement.times] ??
          fail(
            `${where}.events.${measurement.times} is missing: the census row ${of.row} is counted by it`
          );
        const calls = measure(measurement, of.row, {
          open: READS_EVERY_REPOSITORY.includes(of.row) ? facts.openInAll : facts.open,
          of: where,
        });
        const isEvent = measurement.unit === "event";
        const today = times.count * calls.today[budget];
        measuredToday += today;
        timed ||= !isEvent;
        measured.push({
          of,
          label: measurements.length > 1 ? `${of.row} (${measurement.test})` : of.row,
          today,
          tenTimes:
            (isEvent ? TIMES * times.count : (times.most ?? times.count)) * calls.tenTimes[budget],
          how: `${isEvent ? `${TIMES} x ${times.count}` : (times.most ?? times.count)} ${measurement.times} (${times.source}) x ${calls.tenTimes[budget]} calls`,
        });
      }
    } else if (counted !== undefined) {
      ownCount(of, counted);
    } else {
      rest.push(of.row);
    }
  }

  if (change !== undefined) {
    const fixed = (row: string) =>
      given.bounds.some(
        (bound) =>
          bound.kind === "fixed" &&
          bound.budget === budget &&
          bound.name === (bound.of === "row" ? row : caller)
      );
    const ownOfCaller = Object.values(facts.counts).some((counted) => counted.caller === caller);
    for (const row of rest) {
      if (!ownOfCaller && !fixed(row))
        fail(
          `${where}: ${caller} changed in ${change.commit}, and its row ${row} has no line of a test, no count of its own and no fixed bound`
        );
      line({ row, caller }, { today: 0, tenTimes: 0, how: `in the own counts of ${caller}` });
    }
    for (const { of, label, today, tenTimes, how } of measured)
      line(of, { today, tenTimes, how }, label);
    if (lines.length === 0 && !fixed(caller))
      fail(
        `${where}: ${caller} changed in ${change.commit}, and it has no line of a test, no count of its own and no fixed bound`
      );
    return { lines, ratio: null, change: { caller, production, ...change } };
  }

  const left = Math.max(0, production - own);
  const stored = given.kept?.[caller];
  const taken = measuredToday > 0 ? Math.max(1, left / measuredToday) : null;
  const ratio = given.kept === undefined ? taken : (stored ?? (measuredToday > 0 ? 1 : null));
  if (ratio === null) {
    const uncounted = [...new Set([...measured.map(({ of }) => of.row), ...rest])];
    if (uncounted.length > 0 || left > 0 || (rows.length === 0 && lines.length === 0))
      lines.push({
        caller,
        row:
          uncounted.join(", ") ||
          (rows.length === 0 ? "not in the census" : "beyond the counted rows"),
        rows: uncounted,
        today: left,
        tenTimes: TIMES * left,
        how: `${TIMES} x production's count`,
        total: "in",
      });
    return { lines, ratio };
  }
  for (const { of, label, today, tenTimes, how } of measured)
    line(
      of,
      {
        today: today * ratio,
        tenTimes: tenTimes * ratio,
        how: `${how} x ratio ${ratio.toFixed(2)}`,
      },
      label
    );
  if (timed && rest.length > 0)
    fail(
      `${where}.counts.${rest[0]} is missing: ${caller} has rows that time drives, so the ratio does not take this row ten times`
    );
  for (const row of rest)
    line({ row, caller }, { today: 0, tenTimes: 0, how: `in the ratio of ${caller}` });
  return { lines, ratio };
}

function bounded(
  lines: Line[],
  bounds: readonly Bound[],
  installation: string,
  budget: HourlyBudget
): Line[] {
  let result = lines;
  for (const bound of bounds) {
    if (
      bound.budget !== budget ||
      (bound.installation !== undefined && bound.installation !== installation)
    )
      continue;
    const covers = (line: Line) =>
      bound.of === "caller" ? line.caller === bound.name : line.rows.includes(bound.name);
    const covered = result.filter(covers);
    if (bound.of === "row" && covered.some((line) => line.rows.length > 1))
      fail(
        `the bound of ${bound.name} covers a line with other rows; give it for the caller ${covered[0]?.caller}`
      );
    if (covered.length === 0 && bound.kind === "ceiling")
      fail(`the ceiling of ${bound.name} covers no row of ${installation} ${budget}`);
    const tenTimes = covered.reduce((sum, line) => sum + line.tenTimes, 0);
    if (bound.kind === "ceiling" && tenTimes <= bound.requests) continue;
    const rows = [...new Set(covered.flatMap((line) => line.rows))];
    const line: Line = {
      caller: covered[0]?.caller ?? bound.name,
      row: rows.join(", ") || bound.name,
      rows,
      today: covered.reduce((sum, each) => sum + each.today, 0),
      tenTimes: bound.requests,
      how: `${bound.kind === "fixed" ? "a bound in the code" : `a bound in the code, under ${number(tenTimes)}`}: ${bound.source}${bound.total === "apart" ? "; not in the total" : ""}`,
      total: bound.total,
    };
    const place = result.findIndex(covers);
    const others = result.filter((each) => !covers(each));
    result =
      place < 0 ? [...others, line] : [...others.slice(0, place), line, ...others.slice(place)];
  }
  return result;
}

function number(value: number): string {
  return Math.max(0, Math.ceil(value - 1e-9)).toLocaleString("en-US");
}

function markdown(head: string[], rows: string[][]): string {
  const cell = (value: string) => value.replaceAll("|", "\\|").replaceAll("\n", " ");
  return [head, head.map(() => "---"), ...rows]
    .map((row) => `| ${row.map(cell).join(" | ")} |`)
    .join("\n");
}

function shareOf(total: number, limit: number): { said: string; passes: boolean } {
  const share = total / limit;
  const under = (part: number) => `${share < part ? "under" : "not under"} ${100 * part}%`;
  return {
    said: `${number(total)} of ${number(limit)}: ${(100 * share).toFixed(1)}%, ${under(PASS_SHARE)}, ${under(ROOM_SHARE)}`,
    passes: share < PASS_SHARE,
  };
}

type TableInputs = {
  hour: Hour;
  events: Events;
  measure: ReturnType<typeof measurementsOf>;
  census: ReturnType<typeof censusRows>;
  prices: Record<string, Price>;
  bounds: Bound[];
  kept: Ratios | undefined;
};

function makeTable({ hour, events, measure, census, prices, bounds, kept }: TableInputs) {
  const said: string[] = [
    `Production ran ${hour.build}. The hours are out of ${hour.from} to ${hour.to}. The callers that go are left out: ${hour.leaves.join(", ") || "none"}.`,
    `These census rows make no request: ${census.silent.join(", ") || "none"}.`,
  ];
  if (hour.unclosed.length > 0)
    said.push(
      `The receipts of these processes end without a close, at the time given: ${hour.unclosed.join(", ")}.`
    );
  const strange = Object.keys(events.byHand).filter(
    (row) => !census.counted.some((each) => each.row === row)
  );
  if (strange.length > 0) fail(`events.by_hand.${strange[0]} is no row of the census`);
  const byHand = (row: string, budget: HourlyBudget) => {
    const hand = events.byHand[row]?.[budget];
    return hand === undefined
      ? []
      : [`by hand ${number(hand.count)}, not in the total: ${hand.source}`];
  };
  const crossCheck = (requests: Record<string, number>, metric: Record<string, number>) => {
    const sum = (of: Record<string, number>) =>
      Object.values(of).reduce((all, each) => all + each, 0);
    return `Cross-check: the receipts hold ${number(sum(requests))} requests of these callers in the hour, and ${METRIC} ${number(sum(metric))}.`;
  };
  const ratios: Ratios = {};
  const over: string[] = [];
  const names = Object.keys(hour.installations);
  const strangers = Object.keys(events.installations).filter((name) => !names.includes(name));
  if (names.length === 0 || strangers.length > 0)
    fail(
      `the events name ${strangers.join(", ") || "installations"} and the hour names ${names.join(", ") || "none"}`
    );
  for (const [name, peaks] of Object.entries(hour.installations)) {
    const installation =
      events.installations[name] ?? fail(`events.installations.${name} is missing`);
    const judge = (budget: Budget, lines: Line[], amount: (line: Line) => number) => {
      const sum = (which: Line[]) => which.reduce((total, line) => total + amount(line), 0);
      const summed = lines.filter((line) => line.total !== "apart");
      const share = shareOf(sum(summed), installation.limits[budget]);
      if (!share.passes) over.push(`${name} ${BUDGET_TITLES[budget]}`);
      const without = summed.filter((line) => line.total === "with and without");
      return [
        `Total ${share.said}. The limit: ${installation.limitSource}.`,
        ...(without.length === 0
          ? []
          : [
              `Without ${without.map((line) => line.caller).join(", ")}: ${shareOf(sum(summed) - sum(without), installation.limits[budget]).said}.`,
            ]),
      ].join("\n");
    };

    for (const budget of ["rest", "graphql"] as const) {
      const facts = installation[budget];
      const { at, requests, metric } = peaks[budget];
      const where = `events.installations.${name}.${budget}`;
      const known = new Set(census.counted.map((row) => row.row));
      for (const [row, counted] of Object.entries(facts.counts))
        if (known.has(row) === (counted.caller !== undefined))
          fail(
            `${where}.counts.${row} ${known.has(row) ? "names a caller, which the census gives" : "is no row of the census and names no caller"}`
          );
      for (const row of budget === "rest" ? FILE_LISTS : []) {
        const lists = facts.counts[row] ?? fail(`${where}.counts.${row} is missing`);
        if (lists.most === undefined && BOUNDED_FILE_LISTS.includes(row))
          fail(`${where}.counts.${row} has no most, its bound in the code`);
      }
      for (const { row, measurements } of census.counted)
        if (measurements.length > 0 && facts.counts[row] !== undefined)
          fail(`${where}.counts.${row} is not taken: ${measurements[0]?.test} counts this row`);
      for (const row of Object.keys(facts.off))
        if (!known.has(row))
          fail(`${where}.off.${row} is no row of the census that makes a request`);
      const callers = new Set([
        ...census.counted.map((row) => row.caller),
        ...Object.values(facts.counts).flatMap(({ caller }) => caller ?? []),
        ...Object.keys(requests),
      ]);
      const lines: Line[] = [];
      const cuts: NonNullable<ReturnType<typeof callerLines>["change"]>[] = [];
      const taken: Record<string, number | null> = {};
      for (const caller of callers) {
        if (SHARED_COUNT[caller] !== undefined && requests[caller] === undefined) continue;
        const found = callerLines(caller, {
          where,
          budget,
          requests,
          facts,
          rows: census.counted,
          measure,
          changed: events.changed,
          bounds,
          kept:
            kept === undefined
              ? undefined
              : (kept[name]?.[budget] ?? fail(`the ratio file has no ${budget} of ${name}`)),
        });
        lines.push(...found.lines);
        taken[caller] = found.ratio;
        if (found.change !== undefined) cuts.push(found.change);
      }
      ratios[name] = { ...ratios[name], [budget]: taken };
      const final = bounded(lines, bounds, name, budget);
      const points = (line: Line) => {
        if (budget !== "graphql") return line.tenTimes;
        if (line.tenTimes === 0) return 0;
        const price =
          prices[line.caller] ??
          fail(`prices.${line.caller} is missing: ${line.row} sends GraphQL queries`);
        return line.tenTimes * price.points;
      };
      const judged = judge(budget, final, points);
      said.push(
        `### ${name}, ${BUDGET_TITLES[budget]}`,
        `The hour from ${at}, with ${number(facts.open)} open pull requests in the largest repository and ${number(facts.openInAll)} in all.`,
        markdown(
          [
            "Caller",
            "Row",
            "Requests in the hour",
            "At ten times",
            ...(budget === "graphql" ? ["Points"] : []),
            "How",
          ],
          final.map((line) => [
            line.caller,
            line.row,
            number(line.today),
            number(line.tenTimes),
            ...(budget === "graphql" ? [number(points(line))] : []),
            [line.how, ...line.rows.flatMap((row) => byHand(row, budget))].join("; "),
          ])
        ),
        judged,
        ...(metric === undefined ? [] : [crossCheck(requests, metric)]),
        ...(cuts.length === 0
          ? []
          : [
              markdown(
                [
                  "Changed caller",
                  "Commit",
                  "Production sent in the hour",
                  "The head sends at the same events",
                  "Why",
                ],
                cuts.map(({ caller, commit, production, why }) => [
                  caller,
                  commit,
                  number(production),
                  number(
                    final
                      .filter((line) => line.caller === caller)
                      .reduce((sum, line) => sum + line.today, 0)
                  ),
                  why,
                ])
              ),
            ]),
        markdown(
          ["Event or pass of the hour", "Count", "Most at ten times", "Source"],
          Object.entries(facts.events).map(([event, { count: today, most, source }]) => [
            event,
            number(today),
            most === undefined ? "" : number(most),
            source,
          ])
        )
      );
    }

    const search = Object.entries(peaks.search.requests).map(
      ([caller, today]): Line => ({
        caller,
        row: caller,
        rows: [],
        today,
        tenTimes: TIMES * today,
        how: `${TIMES} x production's count`,
        total: "in",
      })
    );
    const judged = judge("search", search, (line) => line.tenTimes);
    said.push(
      `### ${name}, ${BUDGET_TITLES.search}`,
      search.length === 0
        ? "In every minute of the range, no caller searches."
        : `The minute from ${peaks.search.at}.`,
      markdown(
        ["Caller", "Row", "Requests in the minute", "At ten times", "How"],
        search.length === 0
          ? [["none", "no caller searches", "0", "0", "the receipts"]]
          : search.map((line) => [
              line.caller,
              line.row,
              number(line.today),
              number(line.tenTimes),
              line.how,
            ])
      ),
      judged
    );
  }
  const unjudged = Object.entries(hour.unjudged).flatMap(([credential, peaks]) =>
    Object.entries(peaks).flatMap(([budget, { at, requests, metric }]) =>
      Object.entries({
        ...Object.fromEntries(Object.keys(metric ?? {}).map((caller) => [caller, 0])),
        ...requests,
      }).map(([caller, today]) => [
        credential,
        budget,
        at,
        caller,
        number(today),
        number(TIMES * today),
        metric === undefined ? "" : number(metric[caller] ?? 0),
      ])
    )
  );
  if (unjudged.length > 0)
    said.push(
      "### Requests that no installation sent, not judged",
      markdown(
        ["Credential", "Budget", "From", "Caller", "Requests", "At ten times", "By the metric"],
        unjudged
      )
    );
  said.push(
    "### The highest cost of one query",
    markdown(
      ["Caller", "Points", "Query", "Source"],
      Object.entries(prices).map(([caller, { points, query, source }]) => [
        caller,
        String(points),
        query,
        source,
      ])
    ),
    over.length === 0
      ? "Pass: each budget is under 50% of its limit."
      : `Fail: not under 50% of the limit: ${over.join("; ")}.`
  );
  return { said: `${said.join("\n\n")}\n`, ratios, passes: over.length === 0 };
}

type Output = { out: (text: string) => void; err: (text: string) => void };

function requireInHistory(commit: string, head: string, repo: string) {
  for (const id of [commit, head]) if (!/^[0-9a-f]{7,64}$/.test(id)) fail(`${id} is no commit id`);
  const asked = spawnSync("git", ["-C", repo, "merge-base", "--is-ancestor", commit, head], {
    encoding: "utf8",
  });
  if (asked.status !== 0)
    fail(`the commit ${commit} is not in the history of ${head}: ${asked.stderr.trim()}`);
}

function table(argv: string[], output: Output): number {
  const { values } = parseArgs({
    args: argv,
    options: {
      hour: { type: "string" },
      events: { type: "string" },
      lines: { type: "string" },
      census: { type: "string" },
      prices: { type: "string" },
      bounds: { type: "string" },
      "take-ratio": { type: "string" },
      "keep-ratio": { type: "string" },
      head: { type: "string" },
      repo: { type: "string", default: "." },
    },
  });
  const path = (name: "hour" | "events" | "lines" | "census" | "prices" | "bounds") =>
    values[name] ?? fail(`--${name} is missing`);
  const take = values["take-ratio"];
  const keep = values["keep-ratio"];
  if ((take === undefined) === (keep === undefined))
    fail(
      "give one of --take-ratio, which takes the ratio and writes it, and --keep-ratio, which reads it back"
    );
  const events = eventsOf(readJson(path("events")));
  for (const change of Object.values(events.changed).flatMap((each) => Object.values(each)))
    requireInHistory(change.commit, values.head ?? fail("--head is missing"), values.repo);
  const bounds = boundsOf(readJson(path("bounds")));
  const made = makeTable({
    hour: hourOf(readJson(path("hour"))),
    events,
    measure: measurementsOf(readText(path("lines"))),
    census: censusRows(censusOf(readText(path("census"))), events, bounds),
    prices: pricesOf(readJson(path("prices"))),
    bounds,
    kept: keep === undefined ? undefined : ratiosOf(readJson(keep)),
  });
  if (take !== undefined)
    writeFileSync(take, `${JSON.stringify({ installations: made.ratios }, null, 2)}\n`);
  output.out(made.said);
  return made.passes ? 0 : 1;
}

type Series = {
  installation: string;
  resource: string;
  caller: string;
  values: Map<number, number>;
};

async function readRange(
  url: string,
  token: string,
  query: string,
  start: number,
  end: number,
  step: number
): Promise<Series[]> {
  const response = await fetch(url, {
    method: "POST",
    headers: { authorization: `Bearer ${token}` },
    body: new URLSearchParams({
      query,
      start: String(start),
      end: String(end),
      step: String(step),
    }),
  });
  const body = await response.text();
  if (!response.ok)
    return fail(`the metrics endpoint answered HTTP ${response.status}: ${body.slice(0, 500)}`);
  let answer: Fields;
  try {
    answer = fields(JSON.parse(body), "the metrics answer");
  } catch {
    return fail(`the metrics endpoint answered no JSON: ${body.slice(0, 500)}`);
  }
  const data = fields(answer.data, "the metrics answer's data");
  const result = data.result === null ? [] : data.result;
  if (answer.status !== "success" || !Array.isArray(result))
    return fail(`the metrics endpoint answered no range: ${body.slice(0, 500)}`);
  return result.map((each) => {
    const series = fields(each, "a series");
    const metric = fields(series.metric, "a series' labels");
    if (!Array.isArray(series.values)) return fail("a series has no values");
    return {
      installation: text(metric.installation, "the label installation"),
      resource: text(metric.resource, "the label resource"),
      caller: text(metric.caller, "the label caller"),
      values: new Map(
        series.values.map(([at, value]: [number, string]) => [at, Math.round(Number(value))])
      ),
    };
  });
}

function requestsAt(
  series: Series[],
  at: number,
  takes: (caller: string) => boolean
): Record<string, number> {
  const requests: Record<string, number> = {};
  for (const { caller, values } of series) {
    const sent = values.get(at) ?? 0;
    if (sent > 0 && takes(caller)) requests[caller] = (requests[caller] ?? 0) + sent;
  }
  return requests;
}

const RECEIPT = "github-native-cost-receipt/v1";
const CHECKPOINT_SECONDS = 60;

type Attempt = {
  at: number;
  key: string;
  stream: string;
  caller: string;
  label: string;
  api: string;
};
type Stream = {
  process: string;
  seen: Set<number>;
  first: { sequence: number; at: number };
  last: { sequence: number; at: number; kind: string };
};

/**
 * The attempts that asked GET /rate_limit. A receipt names no path. A reading asks the core counter
 * and then GET /rate_limit, and the first one of a process asks for a repository before them.
 */
function rateLimitReads(attempts: Attempt[]): Set<string> {
  const together = new Map<string, Attempt[][]>();
  for (const attempt of attempts
    .filter(({ caller }) => caller === RATE_READING)
    .sort((one, other) => one.at - other.at)) {
    const of = `${attempt.stream} ${attempt.label}`;
    const groups = together.get(of) ?? [];
    together.set(of, groups);
    const group = groups.at(-1);
    const before = group?.at(-1);
    if (group === undefined || before === undefined || attempt.at - before.at > CHECKPOINT_SECONDS)
      groups.push([attempt]);
    else group.push(attempt);
  }
  return new Set(
    [...together.values()]
      .flat()
      .flatMap((group) => group.filter((_, place) => place > 0 && (group.length - place) % 2 === 1))
      .map(({ key }) => key)
  );
}

function receiptsOf(paths: readonly string[], from: number, to: number) {
  const streams = new Map<string, Stream>();
  const attempts: Attempt[] = [];
  const answers = new Map<string, { status: number; resource: string | undefined }>();
  const builds = new Set<string>();
  const hours = new Set<number>();
  for (const path of paths)
    for (const line of readText(path).split("\n")) {
      if (!line.includes(RECEIPT)) continue;
      let record: Fields;
      try {
        record = fields(JSON.parse(line), "a receipt");
      } catch {
        return fail(`${path} holds a receipt that is no JSON: ${line.slice(0, 200)}`);
      }
      const where = `a receipt in ${path}`;
      if (record.schema !== RECEIPT) fail(`${where} is not of ${RECEIPT}: ${line.slice(0, 200)}`);
      const instance = text(record.instance, `${where}: instance`);
      const sequence = count(record.sequence, `${where}: sequence`);
      const kind = text(record.kind, `${where}: kind`);
      const at = Date.parse(text(record.at, `${where}: at`)) / 1000;
      if (Number.isNaN(at)) fail(`${where} has the time ${record.at}`);
      const stream = streams.get(instance) ?? {
        process: text(record.process, `${where}: process`),
        seen: new Set<number>(),
        first: { sequence, at },
        last: { sequence, at, kind },
      };
      streams.set(instance, stream);
      if (stream.seen.has(sequence)) continue;
      stream.seen.add(sequence);
      if (sequence < stream.first.sequence) stream.first = { sequence, at };
      if (sequence > stream.last.sequence) stream.last = { sequence, at, kind };
      if (at >= from && at < to) hours.add(Math.floor((at - from) / 3600));
      const key = `${instance} ${record.attempt}`;
      if (kind === "answer")
        answers.set(key, {
          status: count(record.status, `${where}: status`),
          resource: record.resource === undefined ? undefined : text(record.resource, where),
        });
      if (kind !== "attempt" || at < from || at >= to) continue;
      builds.add(text(record.revision, `${where}: revision`));
      const credential = text(record.credential, `${where}: credential`);
      attempts.push({
        at,
        key,
        stream: instance,
        caller: text(record.caller, `${where}: caller`),
        label:
          credential === "installation"
            ? text(record.installation, `${where}: installation`)
            : credential,
        api: text(record.api, `${where}: api`),
      });
    }
  const unclosed: string[] = [];
  for (const { process, seen, first, last } of streams.values()) {
    const missing = last.sequence - first.sequence + 1 - seen.size;
    if (missing > 0) fail(`the receipts of ${process} lack ${missing} records`);
    if (first.sequence !== 1 && first.at > from + 2 * CHECKPOINT_SECONDS)
      fail(`the receipts of ${process} begin with record ${first.sequence}, inside the range`);
    if (last.kind !== "close" && last.at < to - 2 * CHECKPOINT_SECONDS)
      unclosed.push(`${process} ${new Date(last.at * 1000).toISOString()}`);
  }
  const silent = Array.from({ length: (to - from) / 3600 }, (_, hour) => hour).filter(
    (hour) => !hours.has(hour)
  );
  if (silent.length > 0)
    fail(
      `the receipts hold nothing in ${silent.length} hours of the range, the first from ${new Date((from + (silent[0] ?? 0) * 3600) * 1000).toISOString()}`
    );

  const free = rateLimitReads(attempts);
  const series = (step: number) => {
    const found = new Map<string, Series>();
    for (const { at, key, caller, label, api } of attempts) {
      const answer = answers.get(key);
      if (answer?.status === 304 || free.has(key)) continue;
      const resource =
        answer === undefined
          ? "none"
          : (answer.resource ?? (api === "graphql" ? "graphql" : "none"));
      const name = `${label} ${resource} ${caller}`;
      const each = found.get(name) ?? { installation: label, resource, caller, values: new Map() };
      found.set(name, each);
      const end = from + (Math.floor((at - from) / step) + 1) * step;
      each.values.set(end, (each.values.get(end) ?? 0) + 1);
    }
    return [...found.values()];
  };
  return { hourly: series(3600), byMinute: series(60), builds: [...builds], unclosed };
}

async function metricOf(
  endpoint: string,
  project: string,
  match: string,
  token: string,
  from: number,
  to: number
): Promise<Series[]> {
  const url = `${endpoint.replace(/\/+$/, "")}/v1/projects/${project}/location/global/prometheus/api/v1/query_range`;
  const charged = `status_class!="3xx",caller!="${RATE_READING}"`;
  const metric = `${METRIC}{${[match, charged].filter(Boolean).join(",")}}`;
  const most = `max_over_time(${metric}[1h])`;
  const sent = `sum by (installation, resource, caller) (${most} - (${metric} offset 1h or ${most} * 0))`;
  return await readRange(url, token, sent, from + 3600, to, 3600);
}

async function hour(argv: string[], env: Record<string, string | undefined>): Promise<number> {
  const { values } = parseArgs({
    args: argv,
    options: {
      receipts: { type: "string", multiple: true, default: [] },
      "metrics-endpoint": { type: "string" },
      project: { type: "string" },
      installation: { type: "string", multiple: true, default: [] },
      from: { type: "string" },
      to: { type: "string" },
      leaves: { type: "string", multiple: true, default: [] },
      match: { type: "string", default: "" },
      "rest-hour": { type: "string", multiple: true, default: [] },
      "graphql-hour": { type: "string", multiple: true, default: [] },
      out: { type: "string" },
    },
  });
  const need = (name: "project" | "from" | "to" | "out") =>
    values[name] ?? fail(`--${name} is missing`);
  const time = (name: "from" | "to") => {
    const at = Date.parse(need(name)) / 1000;
    return Number.isInteger(at / 3600) ? at : fail(`--${name} is not the start of an hour`);
  };
  const [from, to] = [time("from"), time("to")];
  if (to - from < RECORDED_HOURS * 3600)
    fail(`the range from --from to --to is under ${RECORDED_HOURS} hours`);
  const names = new Map(
    values.installation.map((given) => {
      const [, name, id] =
        /^([^=]+)=([0-9]+)$/.exec(given) ?? fail(`--installation ${given} is not NAME=ID`);
      return [id ?? "", name ?? ""];
    })
  );
  if (names.size === 0) fail("--installation is missing");
  if (values.receipts.length === 0) fail("--receipts is missing");
  const toldHours = (option: "rest-hour" | "graphql-hour") =>
    new Map(
      values[option].map((given) => {
        const [name = "", taken = ""] = given.split(/=(.*)/);
        const at = Date.parse(taken) / 1000;
        if (
          ![...names.values()].includes(name) ||
          !Number.isInteger(at / 3600) ||
          at < from ||
          at >= to
        )
          fail(
            `--${option} ${given} is not NAME=TIME with an installation and an hour of the range`
          );
        return [name, at];
      })
    );
  const told: Record<Budget, Map<string, number>> = {
    rest: toldHours("rest-hour"),
    graphql: toldHours("graphql-hour"),
    search: new Map(),
  };
  const out = need("out");
  const endpoint = values["metrics-endpoint"];
  const metric =
    endpoint === undefined
      ? undefined
      : await metricOf(
          endpoint,
          need("project"),
          values.match,
          env.METRICS_ACCESS_TOKEN || fail("METRICS_ACCESS_TOKEN is not set"),
          from,
          to
        );
  const { hourly, byMinute, builds, unclosed } = receiptsOf(values.receipts, from, to);

  const stays = (caller: string) => !values.leaves.includes(caller);
  const peaks = (label: string): Record<Budget, Peak> => {
    const of = (budget: Budget, series: Series[], step: number): Peak => {
      const own = (each: Series) =>
        (BUDGET_OF_RESOURCE[each.resource] ??
          fail(`GitHub named the budget ${each.resource}, which this table does not judge`)) ===
        budget;
      const mine = series.filter((each) => each.installation === label && own(each));
      const total = (at: number) =>
        Object.values(requestsAt(mine, at, stays)).reduce((sum, sent) => sum + sent, 0);
      const taken = told[budget].get(names.get(label) ?? "");
      let peak = (taken ?? from) + step;
      let most = total(peak);
      for (let at = peak + step; taken === undefined && at <= to; at += step) {
        const sent = total(at);
        if (sent > most) [peak, most] = [at, sent];
      }
      const counted = metric?.filter(
        (each) =>
          own(each) &&
          (each.installation === label || (label === "app" && each.installation.startsWith("app-")))
      );
      return {
        at: new Date((peak - step) * 1000).toISOString(),
        requests: requestsAt(mine, peak, stays),
        left_out: requestsAt(mine, peak, (caller) => !stays(caller)),
        metric:
          counted === undefined || step !== 3600 ? undefined : requestsAt(counted, peak, stays),
      };
    };
    return {
      rest: of("rest", hourly, 3600),
      graphql: of("graphql", hourly, 3600),
      search: of("search", byMinute, 60),
    };
  };
  const labels = [...new Set(hourly.map(({ installation }) => installation))]
    .filter((label) => !names.has(label))
    .sort();
  const unnamed = labels.filter((label) => /^[0-9]+$/.test(label));
  if (unnamed.length > 0)
    fail(
      `the receipts hold requests of the installations ${unnamed.join(", ")}, which no --installation names`
    );
  const answer: Hour = {
    build: builds.join(", "),
    from: new Date(from * 1000).toISOString(),
    to: new Date(to * 1000).toISOString(),
    leaves: values.leaves,
    unclosed,
    installations: Object.fromEntries([...names].map(([id, name]) => [name, peaks(id)])),
    unjudged: Object.fromEntries(
      labels.map((label) => [
        label,
        Object.fromEntries(
          Object.entries(peaks(label)).filter(
            ([, { requests }]) => Object.keys(requests).length > 0
          )
        ),
      ])
    ),
  };
  writeFileSync(out, `${JSON.stringify(answer, null, 2)}\n`);
  return 0;
}

export async function main(
  argv: string[],
  env: Record<string, string | undefined>,
  output: Output
): Promise<number> {
  const [command, ...rest] = argv;
  try {
    if (command === "hour") return await hour(rest, env);
    if (command === "table") return table(rest, output);
    output.err(USAGE);
    return command === "--help" ? 0 : 2;
  } catch (error) {
    if (!(error instanceof InputError) && !(error instanceof TypeError && "code" in error))
      throw error;
    output.err(`github-budget: ${error.message}\n`);
    return 2;
  }
}

if (import.meta.main) {
  process.exitCode = await main(process.argv.slice(2), process.env, {
    out: (text) => process.stdout.write(text),
    err: (text) => process.stderr.write(text),
  });
}
