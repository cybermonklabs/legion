import { appendFileSync } from "node:fs";

// The time of one row's action alone, for a driver that times a suite's rows by what each one
// drives rather than by how long its `bun test` process ran. A row hands its action, the call that
// drives the code under test and takes every reading its assertions read, to `observeAction`, and
// then asserts on what that call returned: the record of the action's time is written before the
// row's first assertion, so a failing assertion still leaves it. Nothing else of the row is in the
// time: its environment checks, its row guard and directories before the call, its assertions and
// its cleanup hooks after it. This module registers no test and no hook, and with no sink named it
// writes nothing, so a row runs and asserts the same whether a driver times it or not.

/**
 * The variable a driver names one sample's record file in: a path no other sample writes, outside
 * every directory a row's cleanup removes. Each completed action appends one JSON line to it.
 */
const ACTION_RECORDS = "LEGION_ACTION_RECORDS";

/** One line of the record file: the row by its frozen name, the sample, and the action's time. */
interface ActionRecord {
  /** The row's test file, from the repository's root. */
  readonly file: string;
  /** The row's full test name, its describe blocks' names before its own, as the driver selects it. */
  readonly name: string;
  /** The sample the record belongs to: the record file the driver named for it. */
  readonly sample: string;
  /** The action's elapsed time on the monotonic clock (`performance.now()`), in milliseconds. */
  readonly elapsedMs: number;
  /** The action resolved; a thrown action writes no record at all. */
  readonly status: "completed";
}

/**
 * Awaits `action` and returns its observation unchanged. With `LEGION_ACTION_RECORDS` set, it
 * first appends the action's record to that file synchronously, so the record is on disk before
 * the caller's first assertion runs. The clock starts at the call of `action` and stops when it
 * resolves. An action that throws writes no record, and its error reaches the caller as it was.
 */
export async function observeAction<T>(
  row: { readonly file: string; readonly name: string },
  action: () => Promise<T>
): Promise<T> {
  const sink = process.env[ACTION_RECORDS];
  const start = performance.now();
  const observation = await action();
  const elapsedMs = performance.now() - start;
  if (sink !== undefined && sink !== "") {
    const record: ActionRecord = {
      file: row.file,
      name: row.name,
      sample: sink,
      elapsedMs,
      status: "completed",
    };
    appendFileSync(sink, `${JSON.stringify(record)}\n`);
  }
  return observation;
}
