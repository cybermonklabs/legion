import { expect, jest, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { deadlineFor, realTimeDeadline, useRowGuard } from "./deadline";
import { turnsUntil } from "./fake-clock";
import { temporaryDirectories } from "./temporary-directories";

const BUDGET = "LEGION_BUN_BUDGET_END_MS";
const DEADLINE = join(import.meta.dir, "deadline.ts");

const makeDirectory = temporaryDirectories("test-fixtures-deadline");

/** Runs body with BUDGET at end (unset for undefined), and puts back the value the run had. */
async function withBudget<T>(end: number | undefined, body: () => T | Promise<T>): Promise<T> {
  const runs = process.env[BUDGET];
  if (end === undefined) delete process.env[BUDGET];
  else process.env[BUDGET] = String(end);
  try {
    return await body();
  } finally {
    if (runs === undefined) delete process.env[BUDGET];
    else process.env[BUDGET] = runs;
  }
}

/**
 * Runs `bun test <args> <files>` over the given test files, each written to a fresh directory
 * with its body, with BUDGET at end; each file writes `<name>.json` beside itself, which this
 * answers by name.
 */
function childRun(
  files: Readonly<Record<string, string>>,
  args: readonly string[],
  end: number
): Record<string, Record<string, unknown>> {
  const directory = makeDirectory();
  const paths = Object.entries(files).map(([name, body]) => {
    const path = join(directory, `${name}.test.ts`);
    writeFileSync(path, body);
    return path;
  });
  const run = Bun.spawnSync([process.execPath, "test", ...args, ...paths], {
    cwd: directory,
    env: { ...process.env, [BUDGET]: String(end) },
    stdout: "pipe",
    stderr: "pipe",
  });
  const output = `${run.stdout.toString()}${run.stderr.toString()}`;
  expect({ exitCode: run.exitCode, output }).toMatchObject({ exitCode: 0 });
  return Object.fromEntries(
    Object.keys(files).map((name) => [
      name,
      JSON.parse(readFileSync(join(directory, `${name}.json`), "utf8")) as Record<string, unknown>,
    ])
  );
}

test("a wait ends at the end of Bazel's budget when that comes before its row's guard", async () => {
  const end = Date.now() + 20_000;
  await withBudget(end, () => {
    useRowGuard(100_000);
    const start = performance.now();
    const deadline = deadlineFor(start, "a wait");
    expect(deadline.at).toBe(end - performance.timeOrigin);
    expect(deadline.left).toBe(deadline.at - start);
    expect(deadline.source).toBe(
      `at the end of the Bazel test's budget, ${new Date(end).toISOString()} ` +
        `(${BUDGET}, which bazel/bun/runner.sh exports), ` +
        "before the row's guard of 100000 ms (useRowGuard) less its margin of 5000 ms"
    );
  });
});

test("a wait ends by its row's guard when that comes before the end of Bazel's budget", async () => {
  await withBudget(Date.now() + 100_000, () => {
    useRowGuard(20_000);
    const deadline = deadlineFor(performance.now(), "a wait");
    expect(deadline.source).toStartWith("1000 ms before the row's guard of 20000 ms (useRowGuard)");
    expect(deadline.left).toBeLessThanOrEqual(19_000);
  });
});

test("with no end of Bazel's budget set, a wait's deadline is its row's guard's alone", async () => {
  await withBudget(undefined, () => {
    useRowGuard(3_600_000);
    const deadline = deadlineFor(performance.now(), "a wait");
    expect(deadline.source).toStartWith(
      "180000 ms before the row's guard of 3600000 ms (useRowGuard)"
    );
    expect(deadline.left).toBeGreaterThan(3_000_000);
  });
});

test("on the fake clock, the row's real-time deadline passes at the end of Bazel's budget", async () => {
  await withBudget(Date.now() + 200, async () => {
    // The guard ends a second after the row's mark, well after the budget's 200 ms.
    useRowGuard(2_000);
    jest.useFakeTimers();
    try {
      const deadline = realTimeDeadline("a wait on the fake clock");
      await turnsUntil("the row's real-time deadline to pass", () => deadline.passed());
      expect(deadline.source).toContain(`(${BUDGET}, which bazel/bun/runner.sh exports)`);
    } finally {
      jest.useRealTimers();
    }
  });
});

test("with no mark, the real-time deadline names the one of Bazel's budget and the guard that passed first", () => {
  // No preload, so no mark: the guard counts from the call, and the budget's alarm is the one this
  // module armed at its load.
  const body = `import { jest, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { realTimeDeadline } from ${JSON.stringify(DEADLINE)};
test("the real-time deadline", async () => {
  jest.useFakeTimers();
  const deadline = realTimeDeadline("a wait on the fake clock");
  await deadline.reached;
  jest.useRealTimers();
  writeFileSync(import.meta.path.replace(/\\.test\\.ts$/, ".json"), JSON.stringify({ source: deadline.source }));
});
`;
  const budgetFirst = childRun({ wait: body }, ["--timeout", "3000"], Date.now() + 300);
  expect(budgetFirst["wait"]?.["source"]).toContain(
    `(${BUDGET}, which bazel/bun/runner.sh exports)`
  );
  const guardFirst = childRun({ wait: body }, ["--timeout", "1500"], Date.now() + 60_000);
  expect(guardFirst["wait"]?.["source"]).toStartWith(
    "1000 ms before the row's guard of 1500 ms (bun test --timeout)"
  );
});

test("each worker of bun test --parallel ends its waits at the one end it inherited", () => {
  const end = Date.now() + 120_000;
  const body = `import { test } from "bun:test";
import { writeFileSync } from "node:fs";
import { deadlineFor, isParallelWorker } from ${JSON.stringify(DEADLINE)};
test("the end this worker reads", () => {
  const deadline = deadlineFor(performance.now(), "a worker's wait");
  writeFileSync(
    import.meta.path.replace(/\\.test\\.ts$/, ".json"),
    JSON.stringify({ worker: isParallelWorker(), end: deadline.at + performance.timeOrigin, source: deadline.source })
  );
});
`;
  const read = childRun({ a: body, b: body }, ["--parallel=2", "--timeout", "600000"], end);
  for (const name of ["a", "b"]) {
    expect(read[name]?.["worker"]).toBe(true);
    expect(Math.abs(Number(read[name]?.["end"]) - end)).toBeLessThan(1);
    expect(read[name]?.["source"]).toContain(`(${BUDGET}, which bazel/bun/runner.sh exports)`);
  }
});
