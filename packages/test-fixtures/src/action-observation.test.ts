import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { observeAction } from "./action-observation";
import { restoreEnvironment } from "./environment";
import { temporaryDirectories } from "./temporary-directories";

// The variable as a timing driver spells it, which reads the records these rows write: a rename
// in the module alone turns them red, as it would leave the driver with no record.
const SINK = "LEGION_ACTION_RECORDS";
restoreEnvironment([SINK]);

const makeDirectory = temporaryDirectories("test-fixtures-action-observation");

const FILE = "packages/test-fixtures/src/action-observation.test.ts";

/** The lines of the record file at `sink`, each parsed; none where the file is not there. */
function records(sink: string): unknown[] {
  if (!existsSync(sink)) return [];
  return readFileSync(sink, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

test("each completed action appends one completed record, on disk when the caller takes the observation", async () => {
  const sink = join(makeDirectory(), "actions.jsonl");
  process.env[SINK] = sink;
  const observation = { screens: ["started"] };

  const first = await observeAction({ file: FILE, name: "the first row" }, async () => observation);
  // Read before anything is asserted on what the action returned: a caller's first assertion
  // that fails still finds the record written.
  const afterFirst = records(sink);
  await observeAction({ file: FILE, name: "the second row" }, async () => "second");

  expect(first).toBe(observation);
  expect(afterFirst).toEqual([
    {
      file: FILE,
      name: "the first row",
      sample: sink,
      elapsedMs: expect.any(Number),
      status: "completed",
    },
  ]);
  const both = records(sink);
  expect(both).toEqual([
    afterFirst[0],
    {
      file: FILE,
      name: "the second row",
      sample: sink,
      elapsedMs: expect.any(Number),
      status: "completed",
    },
  ]);
  for (const record of both) {
    const { elapsedMs } = record as { readonly elapsedMs: number };
    expect(Number.isFinite(elapsedMs) && elapsedMs >= 0).toBe(true);
  }
});

test("an action that throws leaves no completed record, and its error reaches the caller", async () => {
  const sink = join(makeDirectory(), "actions.jsonl");
  process.env[SINK] = sink;
  const failure = new Error("the pane's wait ran out");

  await expect(
    observeAction({ file: FILE, name: "a row whose action throws" }, async () => {
      throw failure;
    })
  ).rejects.toBe(failure);
  expect(records(sink)).toEqual([]);
});

test("with no record file named, the action runs once and its observation comes back as it was", async () => {
  delete process.env[SINK];
  const observation = { screens: ["started"] };
  let runs = 0;

  const returned = await observeAction({ file: FILE, name: "an untimed row" }, async () => {
    runs += 1;
    return observation;
  });

  expect(returned).toBe(observation);
  expect(runs).toBe(1);
});
