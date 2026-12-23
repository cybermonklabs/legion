import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "./temporary-directories";
import { settled } from "./wait";

// Each row runs a `bun test` of its own over test files it writes, with LEGION_BUN_BUDGET_END_MS
// set as the row needs: ./deadline reads the budget once, when it loads. Each file writes what it
// read to `<name>.json` beside itself.

const BUDGET = "LEGION_BUN_BUDGET_END_MS";
const NAMED_BUDGET = `(${BUDGET}, which bazel/bun/runner.sh exports)`;
const DEADLINE = JSON.stringify(join(import.meta.dir, "deadline.ts"));
const WAIT = JSON.stringify(join(import.meta.dir, "wait.ts"));
const TEMPORARY = JSON.stringify(join(import.meta.dir, "temporary-directories.ts"));
const PRELOAD = ["--preload", join(import.meta.dir, "row-deadline.ts")];

const makeDirectory = temporaryDirectories("test-fixtures-deadline");

interface ChildRun {
  readonly exitCode: number | null;
  readonly output: string;
  readonly read: (name: string) => Record<string, unknown>;
}

/**
 * `bun test <args> <files>` over the given test files, written to a fresh directory, in this
 * process's environment with `env` laid over it (undefined unsets a variable).
 */
async function childRun(
  files: Readonly<Record<string, string>>,
  args: readonly string[],
  env: Readonly<Record<string, string | undefined>>
): Promise<ChildRun> {
  const directory = makeDirectory();
  const paths = Object.entries(files).map(([name, body]) => {
    const path = join(directory, `${name}.test.ts`);
    writeFileSync(path, body);
    return path;
  });
  const environment: Record<string, string | undefined> = { ...process.env, TMPDIR: directory };
  for (const [name, value] of Object.entries(env)) {
    if (value === undefined) delete environment[name];
    else environment[name] = value;
  }
  const child = Bun.spawn([process.execPath, "test", ...args, ...paths], {
    cwd: directory,
    env: environment,
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const [exitCode, stdout, stderr] = await settled(
      "the child bun test",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return {
      exitCode,
      output: `${stdout}${stderr}`,
      read: (name) =>
        JSON.parse(readFileSync(join(directory, `${name}.json`), "utf8")) as Record<
          string,
          unknown
        >,
    };
  } finally {
    child.kill("SIGKILL");
  }
}

/** A child test file whose one row writes the deadline a wait starting now would end by. */
const READS_DEADLINE = `import { test } from "bun:test";
import { writeFileSync } from "node:fs";
import { deadlineFor } from ${DEADLINE};
test("the deadline a wait ends by", () => {
  const deadline = deadlineFor(performance.now(), "a wait");
  writeFileSync(
    import.meta.path.replace(/\\.test\\.ts$/, ".json"),
    JSON.stringify({ end: deadline.at + performance.timeOrigin, left: deadline.left, source: deadline.source })
  );
});
`;

test("a wait ends at the end of Bazel's budget when that comes before its row's guard", async () => {
  const end = Date.now() + 20_000;
  const run = await childRun({ wait: READS_DEADLINE }, [...PRELOAD, "--timeout", "100000"], {
    [BUDGET]: String(end),
  });
  expect(run).toMatchObject({ exitCode: 0 });
  const read = run.read("wait");
  expect(Math.abs(Number(read["end"]) - end)).toBeLessThan(1);
  expect(read["source"]).toStartWith("at the end of the Bazel test's budget");
  expect(read["source"]).toContain(NAMED_BUDGET);
});

test("a wait ends by its row's guard when that comes before the end of Bazel's budget", async () => {
  const run = await childRun({ wait: READS_DEADLINE }, [...PRELOAD, "--timeout", "20000"], {
    [BUDGET]: String(Date.now() + 100_000),
  });
  expect(run).toMatchObject({ exitCode: 0 });
  expect(run.read("wait")["source"]).toStartWith("1000 ms before the row's guard of 20000 ms");
});

test("with no end of Bazel's budget set, a wait's deadline is its row's guard's alone", async () => {
  const run = await childRun({ wait: READS_DEADLINE }, [...PRELOAD, "--timeout", "3600000"], {
    [BUDGET]: undefined,
  });
  expect(run).toMatchObject({ exitCode: 0 });
  const read = run.read("wait");
  expect(read["source"]).toStartWith("180000 ms before the row's guard of 3600000 ms");
  expect(Number(read["left"])).toBeGreaterThan(3_000_000);
});

test("a guard set on the fake clock does not move the row's real-time deadline past Bazel's budget", async () => {
  // The fake clock reads from 0, so a guard set on it counts from 0 rather than from the four
  // seconds this process has run; the budget's alarm, armed in real time, still ends the wait.
  const body = `import { jest, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { realTimeDeadline, useRowGuard } from ${DEADLINE};
import { until } from ${WAIT};
test("the real-time deadline", async () => {
  await until("four seconds of this process's clock", () => performance.now() > 4_000);
  jest.useFakeTimers();
  useRowGuard(100_000);
  const deadline = realTimeDeadline("a wait on the fake clock");
  await deadline.reached;
  jest.useRealTimers();
  writeFileSync(
    import.meta.path.replace(/\\.test\\.ts$/, ".json"),
    JSON.stringify({ late: Date.now() - Number(process.env.${BUDGET}), source: deadline.source })
  );
}, 600_000);
`;
  const run = await childRun({ wait: body }, [...PRELOAD, "--timeout", "600000"], {
    [BUDGET]: String(Date.now() + 4_600),
  });
  expect(run).toMatchObject({ exitCode: 0 });
  const read = run.read("wait");
  expect(Number(read["late"])).toBeLessThan(1_000);
  expect(read["source"]).toContain(NAMED_BUDGET);
});

test("with no mark, the real-time deadline names the one of Bazel's budget and the guard that passed first", async () => {
  // No preload, so no mark: the guard counts from the call.
  const body = `import { jest, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { realTimeDeadline } from ${DEADLINE};
test("the real-time deadline", async () => {
  jest.useFakeTimers();
  const deadline = realTimeDeadline("a wait on the fake clock");
  await deadline.reached;
  jest.useRealTimers();
  writeFileSync(import.meta.path.replace(/\\.test\\.ts$/, ".json"), JSON.stringify({ source: deadline.source }));
});
`;
  const budgetFirst = await childRun({ wait: body }, ["--timeout", "3000"], {
    [BUDGET]: String(Date.now() + 300),
  });
  expect(budgetFirst.read("wait")["source"]).toContain(NAMED_BUDGET);
  const guardFirst = await childRun({ wait: body }, ["--timeout", "1500"], {
    [BUDGET]: String(Date.now() + 60_000),
  });
  expect(guardFirst.read("wait")["source"]).toStartWith(
    "1000 ms before the row's guard of 1500 ms"
  );
});

test("each worker of bun test --parallel ends its waits at the one end it inherited", async () => {
  const end = Date.now() + 120_000;
  const body = `import { test } from "bun:test";
import { writeFileSync } from "node:fs";
import { deadlineFor, isParallelWorker } from ${DEADLINE};
test("the end this worker reads", () => {
  const deadline = deadlineFor(performance.now(), "a worker's wait");
  writeFileSync(
    import.meta.path.replace(/\\.test\\.ts$/, ".json"),
    JSON.stringify({ worker: isParallelWorker(), end: deadline.at + performance.timeOrigin, source: deadline.source })
  );
});
`;
  const run = await childRun({ a: body, b: body }, ["--parallel=2", "--timeout", "600000"], {
    [BUDGET]: String(end),
  });
  expect(run).toMatchObject({ exitCode: 0 });
  for (const name of ["a", "b"]) {
    const read = run.read(name);
    expect(read["worker"]).toBe(true);
    expect(Math.abs(Number(read["end"]) - end)).toBeLessThan(1);
    expect(read["source"]).toContain(NAMED_BUDGET);
  }
});

test("a temporary directory's removal that does not end fails its hook, named, at the end of Bazel's budget", async () => {
  // The removal runs `process.execPath`, which the row points at a stand-in that runs the real
  // bun under a preload that holds. BUN_OPTIONS cannot carry that preload: a Bun.spawn with no env
  // passes the environment its process started with, and in the child's starting environment
  // `bun --preload <file> test` reads `test` as a script to run.
  const directory = makeDirectory();
  const hold = join(directory, "hold.ts");
  writeFileSync(hold, "Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 60_000);\n");
  const standin = join(directory, "held-bun");
  writeFileSync(
    standin,
    `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} --preload ${JSON.stringify(hold)} "$@"\n`,
    { mode: 0o755 }
  );
  const body = `import { test } from "bun:test";
import { temporaryDirectories } from ${TEMPORARY};
const make = temporaryDirectories("held-removal");
test("a row whose directory's removal is held", () => {
  make();
  process.execPath = ${JSON.stringify(standin)};
});
`;
  const run = await childRun({ held: body }, ["--timeout", "600000"], {
    [BUDGET]: String(Date.now() + 3_000),
  });
  expect(run.exitCode).not.toBe(0);
  expect(run.output).toContain("the removal of ");
  expect(run.output).toContain(NAMED_BUDGET);
  expect(run.output).toContain("did not end within its bound");
});

test("a temporary directory's removal that would start after the end of Bazel's budget does not run, and its hook says so", async () => {
  const end = Date.now() - 1_000;
  const body = `import { test } from "bun:test";
import { writeFileSync } from "node:fs";
import { temporaryDirectories } from ${TEMPORARY};
const make = temporaryDirectories("removal-after-budget");
test("a row whose directory's removal starts after Bazel's budget", () => {
  writeFileSync(import.meta.path.replace(/\\.test\\.ts$/, ".json"), JSON.stringify({ made: make() }));
});
`;
  const run = await childRun({ late: body }, ["--timeout", "600000"], { [BUDGET]: String(end) });
  expect(run.exitCode).not.toBe(0);
  expect(run.output).toContain(
    `the removal of ${String(run.read("late")["made"])} did not run: the end of the Bazel ` +
      `test's budget, ${new Date(end).toISOString()} ${NAMED_BUDGET}, passed before it started`
  );
  expect(run.output).not.toContain("within its bound");
});

test("a row hung outside any wait fails by its name a second after the end of Bazel's budget, and a row after it at once", async () => {
  const end = Date.now() + 3_000;
  const body = `import { test } from "bun:test";
test("a hung row", async () => {
  await new Promise(() => undefined);
});
test("a row after the hung one", () => {});
`;
  const run = await childRun({ hung: body }, ["--timeout", "15000", ...PRELOAD], {
    [BUDGET]: String(end),
  });
  const named = `the end of the Bazel test's budget, ${new Date(end).toISOString()} ${NAMED_BUDGET}`;
  expect(run.exitCode).not.toBe(0);
  expect(run.output).toContain(`this row was still running 1000 ms after ${named}`);
  expect(run.output).toContain("(fail) a hung row");
  expect(run.output).toContain(`this row started after ${named}`);
  expect(run.output).toContain("(fail) a row after the hung one");
});

test("a row that starts after the end of Bazel's budget fails at once, by its name", async () => {
  const end = Date.now() - 1_000;
  const body = `import { test } from "bun:test";
test("a late row", () => {});
`;
  const run = await childRun({ late: body }, ["--timeout", "15000", ...PRELOAD], {
    [BUDGET]: String(end),
  });
  expect(run.exitCode).not.toBe(0);
  expect(run.output).toContain(
    `this row started after the end of the Bazel test's budget, ${new Date(end).toISOString()} ` +
      `${NAMED_BUDGET}, so it fails at once`
  );
  expect(run.output).toContain("(fail) a late row");
});

test("a wait racing the end of Bazel's budget fails its row with its own words, not the hung row's", async () => {
  const body = `import { test } from "bun:test";
import { until } from ${WAIT};
test("a row whose wait races the budget", async () => {
  await until("a fact that never comes", () => false);
});
`;
  const run = await childRun({ racing: body }, ["--timeout", "15000", ...PRELOAD], {
    [BUDGET]: String(Date.now() + 3_000),
  });
  expect(run.exitCode).not.toBe(0);
  expect(run.output).toContain(
    "until gave up waiting for a fact that never comes, at the end of the Bazel test's budget"
  );
  expect(run.output).not.toContain("still running");
});
