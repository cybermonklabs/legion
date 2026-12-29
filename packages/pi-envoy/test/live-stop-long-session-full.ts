import { mkdtempSync, rmSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { FULL_WINDOWS, longSessionCase } from "./live-stop-long-session";

const DEADLINE_MS = 266_000;

process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + DEADLINE_MS);

const directories: string[] = [];
const longSession = longSessionCase((suffix = "") => {
  const directory = mkdtempSync(join(bunModuleRoot(), `live-stop-omp-${suffix}`));
  directories.push(directory);
  return directory;
});

let finishing: Promise<never> | undefined;

function finish(code: number): Promise<never> {
  finishing ??= Promise.resolve().then(async (): Promise<never> => {
    const failures: unknown[] = [];
    try {
      await longSession.close();
    } catch (error) {
      failures.push(error);
    } finally {
      for (const directory of directories) {
        try {
          rmSync(directory, { force: true, recursive: true });
        } catch (error) {
          failures.push(error);
        }
      }
    }
    for (const failure of failures) console.error(failure);
    process.exit(code === 0 && failures.length > 0 ? 1 : code);
  });
  return finishing;
}

if (longSession.skip) {
  console.error(
    "the full-window live Stop case needs LEGION_TEST_OMP, an Oh My Pi binary, and LEGION_TEST_NATS_URL, a NATS server"
  );
  process.exit(2);
}

const overrun = setTimeout(() => {
  console.error(`the full-window live Stop case did not end within ${DEADLINE_MS} ms`);
  void finish(124);
}, DEADLINE_MS);

const started = performance.now();
const outcome = await longSession.failures(FULL_WINDOWS).then(
  (failures) => ({ failures }),
  (error: unknown) => ({ error })
);
clearTimeout(overrun);
if (finishing) await finishing;
const seconds = ((performance.now() - started) / 1_000).toFixed(1);
if ("error" in outcome) {
  console.error(outcome.error);
  console.error(`the full-window live Stop case failed to run, after ${seconds} s`);
  await finish(1);
} else if (outcome.failures.length > 0) {
  for (const failure of outcome.failures) console.error(failure);
  console.error(`the full-window live Stop case failed, after ${seconds} s`);
  await finish(1);
} else {
  console.log(`the full-window live Stop case passed, in ${seconds} s`);
  await finish(0);
}
