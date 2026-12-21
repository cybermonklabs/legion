import { expect, test } from "bun:test";
import { deadlineFor, markRow, runnerFrom, useRowGuard } from "./deadline";

test("the declared guard wins over any command-line --timeout", () => {
  // The preload's setDefaultTimeout wins over --timeout for Bun's own kill, so the deadline the
  // waits end by follows the declared guard too, whatever the command line carries.
  expect(runnerFrom(["bun", "test", "--timeout", "5000", "./a.test.ts"], 300_000)).toEqual({
    inBunTest: true,
    guardMs: 300_000,
  });
});

test("useRowGuard gives a row its own deadline; a row without it gets the command's guard", () => {
  expect(deadlineFor(performance.now(), "a bare row").source).toContain("(bun test --timeout)");
  useRowGuard(123_456);
  expect(deadlineFor(performance.now(), "a cold row").source).toContain("123456 ms (useRowGuard)");
  markRow();
  expect(deadlineFor(performance.now(), "the next row").source).toContain("(bun test --timeout)");
  expect(() => useRowGuard(0)).toThrow("useRowGuard needs whole milliseconds above zero");
});
