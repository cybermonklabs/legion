import { execFileSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { isAbsolute, join, resolve } from "node:path";
import { z } from "zod";

const resultIdSchema = z.object({
  label: z.string(),
  configuration: z.object({ id: z.string() }),
  run: z.number(),
  shard: z.number(),
  attempt: z.number(),
});
export const caseSchema = z.object({
  name: z.string(),
  status: z.enum(["pass", "fail", "skip", "unfinished"]),
});
export const rawSchema = z.object({
  id: resultIdSchema,
  status: z.string(),
  execution: z.string(),
});
// What the comparator reads of a capture's test-results.jsonl: identity and status, which must
// match BEP's. It never reads the execution hint the capture copies there: BEP alone gives each
// result's kind, as ci-report's reader takes it, so a stale or missing copy changes no kind.
const copiedSchema = rawSchema.pick({ id: true, status: true });
export const summarySchema = z.object({
  label: z.string(),
  configuration: z.string(),
  status: z.string(),
  runs: z.number(),
  shards: z.number(),
  total: z.number(),
});
const eventSchema = z
  .object({
    id: z
      .object({
        testResult: resultIdSchema.optional(),
        targetConfigured: z.object({ label: z.string() }).optional(),
        testSummary: z
          .object({ label: z.string(), configuration: z.object({ id: z.string() }) })
          .optional(),
      })
      .passthrough(),
    configured: z
      .object({ targetKind: z.string(), tag: z.array(z.string()).default([]) })
      .optional(),
    testResult: z
      .object({
        status: z.string(),
        cachedLocally: z.boolean().optional(),
        executionInfo: z
          .object({ cachedRemotely: z.boolean().optional() })
          .passthrough()
          .optional(),
        testActionOutput: z.array(z.object({ name: z.string(), uri: z.string() })).default([]),
      })
      .optional(),
    testSummary: z
      .object({
        overallStatus: z.string(),
        runCount: z.number().default(1),
        shardCount: z.number().default(1),
        totalRunCount: z.number().default(0),
      })
      .optional(),
  })
  .passthrough();
const graphSchema = z.object({
  type: z.literal("RULE"),
  rule: z.object({
    name: z.string(),
    attribute: z.array(
      z.object({ name: z.string(), stringListValue: z.array(z.string()).optional() })
    ),
  }),
});
export const selectionSchema = z.object({
  commit: z.string(),
  base: z.string(),
  configuration: z.string(),
  universe: z.array(z.object({ label: z.string(), tags: z.array(z.string()) })),
  reached: z.array(z.string()),
  not_selected: z.array(z.string()),
});
const manifestSchema = z.object({
  invocations: z.array(
    z
      .object({
        commit: z.string(),
        directory: z.string(),
        graph: z.string().optional(),
        job: z.string().optional(),
        unit: z.string().optional(),
        check_run_id: z.number().int().positive().optional(),
      })
      // A job/unit group is ordered by its reporter's check run, so a missing ID would tie every
      // run; only the legacy form, which lacks job or unit, is keyed by its directory instead.
      .refine(
        (entry) =>
          entry.job === undefined || entry.unit === undefined || entry.check_run_id !== undefined,
        {
          path: ["check_run_id"],
          error:
            "an invocation that gives job and unit needs check_run_id, the check-run ID of the job that reported it",
        }
      )
  ),
  selections: z
    .array(z.object({ path: z.string(), check_run_id: z.number().int().positive() }))
    .default([]),
});
const actualSchema = z.object({
  checks: z.array(
    z.object({
      block_id: z.string(),
      ci_config: z.string().optional(),
      ci: z
        .object({
          commit: z.string(),
          target: z.string(),
          test: z.string().optional(),
          state: z.string(),
          execution: z.array(z.string()).optional(),
          selection_base: z.string().optional(),
          source_commit: z.string().optional(),
        })
        .optional(),
    })
  ),
});
type RawRecord = z.infer<typeof rawSchema> & {
  tags: string[];
  cases: z.infer<typeof caseSchema>[];
};
interface CapturedInvocation {
  configuration: string;
  records: RawRecord[];
  summaries: z.infer<typeof summarySchema>[];
}

/** The captured run's head, tested merge tree and base, as `capturedIdentity` reads them. */
export interface CapturedIdentity {
  head: string;
  tree: string;
  base: string;
}
export function capturedIdentity(directory: string): CapturedIdentity {
  const sha = z.string().regex(/^[0-9a-f]{40}$/);
  const event = z
    .object({ sha, pull_request: z.object({ base_sha: sha }) })
    .parse(JSON.parse(readFileSync(join(directory, "event-fields/event-fields.json"), "utf8")));
  const merge = z
    .object({ sha, parents: z.tuple([sha, sha]) })
    .parse(JSON.parse(readFileSync(join(directory, "merge.json"), "utf8")));
  equalEvidence("captured tested merge", merge.sha, event.sha);
  equalEvidence("captured first parent", merge.parents[0], event.pull_request.base_sha);
  return { head: merge.parents[1], tree: merge.sha, base: merge.parents[0] };
}
function jsonLines(path: string): unknown[] {
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line): unknown => JSON.parse(line));
}
function normal(label: string): string {
  return label.startsWith("@@//") ? label.slice(2) : label;
}
function configurationSet(names: string[]): string {
  return [...new Set(names.filter((name) => name !== "ci" && name !== ""))].sort().join(" ");
}
const failedStatuses = [
  "FAILED",
  "TIMEOUT",
  "REMOTE_FAILURE",
  "INCOMPLETE",
  "FAILED_TO_BUILD",
  "TOOL_HALTED_BEFORE_TESTING",
];
function canonical(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(canonical).join(",")}]`;
  if (value !== null && typeof value === "object") {
    const entries = Object.entries(value).sort(([a], [b]) => a.localeCompare(b));
    return `{${entries.map(([key, child]) => `${JSON.stringify(key)}:${canonical(child)}`).join(",")}}`;
  }
  return JSON.stringify(value) ?? "undefined";
}
export function equalEvidence(what: string, actual: unknown, expected: unknown): void {
  if (canonical(actual) !== canonical(expected))
    throw new Error(
      `${what} mismatch: actual ${JSON.stringify(actual)}, expected ${JSON.stringify(expected)}`
    );
}
function outputPath(directory: string, uri: string): string {
  const suffix = uri.split("/testlogs/")[1];
  if (
    !uri.startsWith("file://") ||
    !suffix ||
    isAbsolute(suffix) ||
    suffix.split("/").includes("..")
  )
    throw new Error("unsafe captured testlog reference");
  return join(directory, "testlogs", suffix);
}
// ElementTree is independent of ci-report's Go decoder. Names come from the runner's nested
// suites, not target/job conclusions. Bazel's generated wrapper cases are not selectable tests.
const junitOracle = `import json,sys,xml.etree.ElementTree as E
root=E.parse(sys.argv[1]).getroot()
if root.tag not in ('testsuite','testsuites'): raise ValueError('unrecognized JUnit root')
rows=[]
def walk(node,path):
    if node.tag=='testsuite':
        if 'Generated test.log' in (node.findtext('system-out') or ''): return
        if node.get('name'): path=path+[node.get('name')]
    for child in node:
        if child.tag in ('testsuite','testsuites'): walk(child,path)
        elif child.tag=='testcase':
            name=child.get('name')
            if not name: raise ValueError('JUnit case lacks name')
            parts=path[:]; cls=child.get('classname')
            if cls and (not parts or parts[-1]!=cls): parts.append(cls)
            status='fail' if child.find('failure') is not None or child.find('error') is not None else 'skip' if child.find('skipped') is not None or child.get('status') in ('notrun','disabled') else 'pass'
            rows.append(dict(name=' / '.join(parts+[name]),status=status))
walk(root,[])
print(json.dumps(rows))`;
interface PlaywrightSuite {
  title?: string;
  specs: {
    title: string;
    tests: {
      projectName: string;
      expectedStatus: string;
      results: { retry: number; status: string }[];
    }[];
  }[];
  suites: PlaywrightSuite[];
}
const playwrightSuite: z.ZodType<PlaywrightSuite> = z.lazy(() =>
  z.object({
    title: z.string().optional(),
    suites: z.array(playwrightSuite).default([]),
    specs: z
      .array(
        z.object({
          title: z.string(),
          tests: z.array(
            z.object({
              projectName: z.string(),
              expectedStatus: z.string(),
              results: z.array(z.object({ retry: z.number(), status: z.string() })),
            })
          ),
        })
      )
      .default([]),
  })
);

function readCapturedInvocation(directory: string, graphPath?: string): CapturedInvocation {
  const events = jsonLines(join(directory, "bep.json")).map((row) => eventSchema.parse(row));
  const raw = jsonLines(join(directory, "test-results.jsonl")).map((row) =>
    copiedSchema.parse(row)
  );
  const configs = z
    .array(z.string())
    .parse(JSON.parse(readFileSync(join(directory, "configs.json"), "utf8")));
  const graph = new Map<string, string[]>();
  if (graphPath !== undefined)
    for (const value of jsonLines(graphPath)) {
      const row = graphSchema.parse(value);
      graph.set(
        normal(row.rule.name),
        [...(row.rule.attribute.find((attr) => attr.name === "tags")?.stringListValue ?? [])].sort()
      );
    }
  const configured = new Map<string, NonNullable<z.infer<typeof eventSchema>["configured"]>>();
  const results = new Map<string, NonNullable<z.infer<typeof eventSchema>["testResult"]>>();
  const summaries: CapturedInvocation["summaries"] = [];
  for (const event of events) {
    if (event.id.targetConfigured && event.configured)
      configured.set(normal(event.id.targetConfigured.label), event.configured);
    if (event.id.testResult && event.testResult) {
      const key = canonical({ ...event.id.testResult, label: normal(event.id.testResult.label) });
      if (results.has(key)) throw new Error("BEP repeats a result identity");
      results.set(key, event.testResult);
    }
    if (event.id.testSummary && event.testSummary)
      summaries.push({
        label: normal(event.id.testSummary.label),
        configuration: event.id.testSummary.configuration.id,
        status: event.testSummary.overallStatus,
        runs: event.testSummary.runCount || 1,
        shards: event.testSummary.shardCount || 1,
        total: event.testSummary.totalRunCount,
      });
  }
  const seen = new Set<string>();
  const records: RawRecord[] = raw.map((row) => {
    const id = { ...row.id, label: normal(row.id.label) };
    const key = canonical(id);
    const result = results.get(key);
    if (!result || seen.has(key))
      throw new Error(`${id.label}: raw identity missing from BEP or repeated`);
    seen.add(key);
    // A flipped source status is a named evidence mismatch, never an empty/missing fixture.
    equalEvidence(`${id.label} status`, row.status, result.status);
    // ci-report's rule: cachedLocally, else executionInfo.cachedRemotely, else executed.
    const execution = result.cachedLocally
      ? "reused-local"
      : result.executionInfo?.cachedRemotely
        ? "reused-remote"
        : "executed";
    const rule = configured.get(id.label);
    if (!rule) throw new Error(`${id.label}: no tested-graph configuration`);
    const tags = [...rule.tag].sort();
    if (graphPath !== undefined) {
      if (!graph.has(id.label)) throw new Error(`${id.label}: missing from tested source graph`);
      equalEvidence(`${id.label} tested graph tags`, tags, graph.get(id.label));
    }
    const outputs = new Map(
      result.testActionOutput.map((entry) => [entry.name, outputPath(directory, entry.uri)])
    );
    const logPath = outputs.get("test.log");
    const playwrightPath = outputs.get("test.outputs/playwright-report.json");
    const xmlPath = outputs.get("test.xml");
    const log = logPath === undefined ? "" : readFileSync(logPath, "utf8");
    let cases: RawRecord["cases"] = [];
    if (playwrightPath !== undefined) {
      const report = z
        .object({ suites: z.array(playwrightSuite) })
        .parse(JSON.parse(readFileSync(playwrightPath, "utf8")));
      const walk = (suite: PlaywrightSuite, path: string[]): void => {
        const here = suite.title ? [...path, suite.title] : path;
        for (const spec of suite.specs)
          for (const test of spec.tests) {
            const last = [...test.results].sort((a, b) => a.retry - b.retry).at(-1);
            const status =
              last?.status ?? (test.expectedStatus === "skipped" ? "skipped" : "interrupted");
            const statuses: Record<string, RawRecord["cases"][number]["status"]> = {
              passed: "pass",
              failed: "fail",
              timedOut: "fail",
              skipped: "skip",
              interrupted: "unfinished",
            };
            if (!statuses[status]) throw new Error(`unknown Playwright status ${status}`);
            cases.push({
              name: [test.projectName, ...here, spec.title].join(" / "),
              status: statuses[status],
            });
          }
        for (const child of suite.suites) walk(child, here);
      };
      for (const suite of report.suites) walk(suite, []);
    } else if (rule.targetKind === "go_test rule") {
      const associationSchema = z.object({ id: resultIdSchema, events: z.string() });
      const association = jsonLines(join(directory, "go-cases.jsonl"))
        .map((entry) => associationSchema.parse(entry))
        .find((entry) => canonical(entry.id) === canonical(row.id));
      if (!association || association.events.includes("/"))
        throw new Error(`${id.label}: no safe Go case association`);
      const states = new Map<string, RawRecord["cases"][number]["status"]>();
      for (const value of jsonLines(join(directory, "cases", association.events))) {
        const event = z.object({ Test: z.string().optional(), Action: z.string() }).parse(value);
        if (event.Test && event.Action === "run") states.set(event.Test, "unfinished");
        if (
          event.Test &&
          (event.Action === "pass" || event.Action === "fail" || event.Action === "skip")
        )
          states.set(event.Test, event.Action);
      }
      cases = [...states]
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([name, status]) => ({ name, status }));
    } else if (xmlPath !== undefined) {
      cases = z.array(caseSchema).parse(
        JSON.parse(
          execFileSync("python3", ["-c", junitOracle, xmlPath], {
            encoding: "utf8",
            maxBuffer: 8 * 1024 * 1024,
          })
        )
      );
    } else if (/\(pass\)|\(fail\)|=== RUN|Running [1-9][0-9]* tests?/.test(log)) {
      throw new Error(`${id.label}: case-bearing log has no structured case record`);
    }
    return { id, status: row.status, execution, tags, cases };
  });
  equalEvidence("complete result identity set", records.length, results.size);
  return { configuration: configurationSet(configs), records, summaries };
}

export function compareCapturedReport(
  actual: CapturedInvocation,
  directory: string,
  graphPath?: string
): void {
  const expected = readCapturedInvocation(directory, graphPath);
  equalEvidence("declared configuration", actual.configuration, expected.configuration);
  const order = (a: RawRecord, b: RawRecord): number =>
    canonical(a.id).localeCompare(canonical(b.id));
  const held = [...actual.records].sort(order);
  const wanted = [...expected.records].sort(order);
  equalEvidence("target count", held.length, wanted.length);
  for (const [index, row] of wanted.entries()) {
    const got = held[index];
    equalEvidence(`${row.id.label} target identity`, got.id, row.id);
    equalEvidence(`${row.id.label} status`, got.status, row.status);
    equalEvidence(`${row.id.label} execution`, got.execution, row.execution);
    equalEvidence(`${row.id.label} tagged-target tags`, got.tags, row.tags);
    // XML may interleave nested suites and direct cases; compare identities/statuses as a
    // multiset, retaining duplicates, rather than require a decoder's traversal order.
    const orderCase = (a: RawRecord["cases"][number], b: RawRecord["cases"][number]): number =>
      a.name.localeCompare(b.name) || a.status.localeCompare(b.status);
    equalEvidence(
      `${row.id.label} exact runner cases`,
      [...got.cases].sort(orderCase),
      [...row.cases].sort(orderCase)
    );
  }
  const orderSummary = (
    a: CapturedInvocation["summaries"][number],
    b: CapturedInvocation["summaries"][number]
  ): number => canonical(a).localeCompare(canonical(b));
  equalEvidence(
    "completed Bazel summaries",
    [...actual.summaries].sort(orderSummary),
    [...expected.summaries].sort(orderSummary)
  );
}

interface CompareOptions {
  actual: string;
  records: string;
  check: string;
  target: string;
  head: string;
  testCase?: string;
}
// Keeps each key's rows with the greatest check-run ID, equal-newest rows together. An invocation
// of the legacy form, which lacks job or unit, may leave its ID out, which reads as 0; one with
// job and unit must give a positive ID, as a selection must.
function retainNewest<T extends { check_run_id?: number }>(
  groups: Map<string, T[]>,
  key: string,
  row: T
): void {
  const held = groups.get(key);
  if (held === undefined) {
    groups.set(key, [row]);
    return;
  }
  const id = row.check_run_id ?? 0;
  const newest = held[0].check_run_id ?? 0;
  if (id > newest) groups.set(key, [row]);
  else if (id === newest) held.push(row);
}
interface InvocationOutcome {
  state: "pass" | "fail" | "no_result";
  execution: string[];
}
// One invocation's verdict from its requested-target rows: raw retries fold only within their
// configured run/shard, and a pass names the execution kinds of its final grid.
function invocationOutcome(
  target: CapturedInvocation,
  testCase: string | undefined,
  external: boolean
): InvocationOutcome {
  const { records, summaries } = target;
  const final = new Map<string, RawRecord>();
  for (const row of records) {
    const key = `${row.id.configuration.id}/${row.id.run}/${row.id.shard}`;
    if ((final.get(key)?.id.attempt ?? 0) < row.id.attempt) final.set(key, row);
  }
  const effective = [...final.values()];
  // A failed completed summary fails even when the report has no result rows.
  const hardFailure =
    summaries.some((row) => failedStatuses.includes(row.status)) ||
    effective.some(
      (row) =>
        failedStatuses.includes(row.status) ||
        (testCase !== undefined &&
          row.cases.some((test) => test.name === testCase && test.status === "fail"))
    );
  if (hardFailure) return { state: "fail", execution: [] };
  const casesByRun = new Map<string, RawRecord["cases"]>();
  if (testCase !== undefined)
    for (const row of effective) {
      const key = canonical([row.id.configuration.id, row.id.run]);
      const copies = casesByRun.get(key) ?? [];
      copies.push(...row.cases.filter((test) => test.name === testCase));
      casesByRun.set(key, copies);
    }
  const casesPass = [...casesByRun.values()].every(
    (copies) => copies.length === 1 && copies[0].status === "pass"
  );
  const complete =
    summaries.length > 0 &&
    effective.every((row) =>
      summaries.some((summary) => summary.configuration === row.id.configuration.id)
    ) &&
    summaries.every((summary) => {
      const grid = effective.filter((row) => row.id.configuration.id === summary.configuration);
      return (
        ["PASSED", "FLAKY"].includes(summary.status) &&
        summary.runs >= 1 &&
        summary.shards >= 1 &&
        records.filter((row) => row.id.configuration.id === summary.configuration).length ===
          summary.total &&
        grid.length === summary.runs * summary.shards &&
        grid.every(
          (row) =>
            Number.isInteger(row.id.run) &&
            row.id.run >= 1 &&
            row.id.run <= summary.runs &&
            Number.isInteger(row.id.shard) &&
            row.id.shard >= 1 &&
            row.id.shard <= summary.shards
        )
      );
    });
  // A summary-only report has no effective row, so it is never a vacuous pass.
  if (
    effective.length > 0 &&
    effective.every((row) => row.status === "PASSED") &&
    complete &&
    casesPass &&
    (!external || effective.every((row) => row.execution === "executed"))
  )
    return {
      state: "pass",
      execution: [...new Set(effective.map((row) => row.execution))].sort(),
    };
  return { state: "no_result", execution: [] };
}
function compareResults(options: CompareOptions): string {
  const actual = actualSchema.parse(JSON.parse(readFileSync(options.actual, "utf8")));
  const check = actual.checks.find((row) => row.block_id === options.check);
  if (!check?.ci) throw new Error(`${options.check}: actual answer holds no target CI result`);
  const ci = check.ci;
  const reportedExecution = [...(ci.execution ?? [])].sort();
  equalEvidence("requested head", ci.commit, options.head);
  equalEvidence("requested target", ci.target, options.target);
  equalEvidence("exact case", ci.test ?? "", options.testCase ?? "");
  const root = resolve(options.records);
  // evidence.json is an input manifest of captured heads/directories, never expected verdicts.
  const manifestPath = join(root, "evidence.json");
  const manifest = manifestSchema.parse(
    existsSync(manifestPath)
      ? JSON.parse(readFileSync(manifestPath, "utf8"))
      : {
          invocations: [
            {
              commit: capturedIdentity(root).head,
              directory: "envoy-client",
            },
          ],
          selections: [],
        }
  );
  const invocations = manifest.invocations.map((entry) => {
    const data = readCapturedInvocation(
      resolve(root, entry.directory),
      entry.graph
        ? resolve(root, entry.graph)
        : existsSync(join(root, "graph/graph.jsonl"))
          ? join(root, "graph/graph.jsonl")
          : undefined
    );
    // The whole capture is validated above; only the requested target's rows decide below.
    const target: CapturedInvocation = {
      configuration: data.configuration,
      records: data.records.filter((row) => row.id.label === options.target),
      summaries: data.summaries.filter((row) => row.label === options.target),
    };
    return { ...entry, target };
  });
  // The reporting relay orders snapshots; their raw producer identity belongs to changes.
  const selections = manifest.selections.flatMap((entry) =>
    z
      .array(selectionSchema)
      .parse(JSON.parse(readFileSync(resolve(root, entry.path), "utf8")))
      .map((row) => ({ ...row, check_run_id: entry.check_run_id }))
  );
  for (const selection of selections) {
    equalEvidence(
      "selection universe partition",
      [...selection.reached, ...selection.not_selected].sort(),
      selection.universe.map((row) => row.label).sort()
    );
  }
  const configuration = configurationSet((check.ci_config ?? "").split(/\s+/));
  let current = options.head;
  let immediate = "";
  let external = false;
  let state = "no_result";
  let execution: string[] = [];
  const seen = new Set<string>();
  while (!seen.has(current) && seen.size <= 4096) {
    seen.add(current);
    const groups = new Map<string, typeof invocations>();
    for (const entry of invocations.filter(
      (entry) =>
        entry.commit === current &&
        (entry.target.records.length > 0 || entry.target.summaries.length > 0)
    )) {
      const key =
        entry.job === undefined || entry.unit === undefined
          ? entry.directory
          : `${entry.job}/${entry.unit}/${entry.target.configuration}`;
      retainNewest(groups, key, entry);
    }
    const at = [...groups.values()].flat();
    // Only snapshots whose universe names the target compete for that configuration's newest.
    const selectionGroups = new Map<string, typeof selections>();
    for (const row of selections.filter(
      (row) =>
        row.commit === current && row.universe.some((target) => target.label === options.target)
    )) {
      retainNewest(selectionGroups, row.configuration, row);
    }
    const matching = [...selectionGroups.values()].flat();
    external ||=
      at.some((entry) => entry.target.records.some((row) => row.tags.includes("external"))) ||
      matching.some((row) =>
        row.universe.some(
          (target) => target.label === options.target && target.tags.includes("external")
        )
      );
    const eligible = matching.filter(
      (row) => configuration === "" || row.configuration === configuration
    );
    const passingGroups: { checkRunID: number; execution: string[] }[] = [];
    let failed = false;
    let incomplete = false;
    for (const group of groups.values()) {
      const outcomes = group.map((entry) =>
        invocationOutcome(entry.target, options.testCase, external)
      );
      if (outcomes.some((outcome) => outcome.state === "fail")) {
        failed = true;
        continue;
      }
      if (configuration !== "" && configuration !== group[0].target.configuration) continue;
      if (outcomes.some((outcome) => outcome.state === "no_result")) {
        incomplete = true;
        continue;
      }
      passingGroups.push({
        checkRunID: group[0].check_run_id ?? 0,
        execution: [...new Set(outcomes.flatMap((outcome) => outcome.execution))].sort(),
      });
    }
    if (failed || passingGroups.length > 0) {
      state = failed ? (current === options.head ? "fail" : "no_result") : "pass";
      if (!failed) {
        const newest = Math.max(...passingGroups.map((group) => group.checkRunID));
        const candidates = passingGroups.filter((group) => group.checkRunID === newest);
        // Equal check-run groups are explained by server report IDs, absent from raw captures.
        // Either tied group's independently computed execution set can therefore be the answer.
        execution =
          candidates.find((group) => canonical(group.execution) === canonical(reportedExecution))
            ?.execution ?? candidates[0].execution;
      }
      break;
    }
    if (incomplete || eligible.some((row) => row.reached.includes(options.target))) break;
    const bases = [
      ...new Set(
        eligible.filter((row) => row.not_selected.includes(options.target)).map((row) => row.base)
      ),
    ];
    if (bases.length !== 1) break;
    immediate ||= bases[0];
    current = bases[0];
  }
  equalEvidence(`${options.target} status/verdict`, ci.state, state);
  if (state === "pass") {
    equalEvidence(`${options.target} execution provenance`, reportedExecution, execution);
    equalEvidence("immediate selection base", ci.selection_base ?? "", immediate);
    equalEvidence("terminal source commit", ci.source_commit ?? options.head, current);
  }
  return `agreement: ${options.target} at ${options.head}; status/verdict ${state}; case ${options.testCase ?? "whole target"}; execution ${execution.join(",") || "none"}; base ${immediate || "none"}; terminal ${current}; external rule checked`;
}

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    const values = new Map<string, string>();
    for (let index = 0; index < args.length; index += 2) {
      const name = args[index];
      const value = args[index + 1];
      if (
        !["--actual", "--records", "--check", "--target", "--head", "--test-case"].includes(name) ||
        !value ||
        values.has(name)
      )
        throw new Error(
          "usage: --actual <json> --records <directory> --check <block-id> --target <label> --head <sha> [--test-case <exact-case>]"
        );
      values.set(name, value);
    }
    const options = z
      .object({
        actual: z.string(),
        records: z.string(),
        check: z.string(),
        target: z.string(),
        head: z.string(),
        testCase: z.string().optional(),
      })
      .parse({
        actual: values.get("--actual"),
        records: values.get("--records"),
        check: values.get("--check"),
        target: values.get("--target"),
        head: values.get("--head"),
        testCase: values.get("--test-case"),
      });
    console.log(compareResults(options));
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
