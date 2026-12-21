import { expect } from "bun:test";
import { hostGate } from "@legion/test-fixtures/host-tools";
import {
  asserted,
  client,
  esc,
  expectRefused,
  expectWholeRun,
  failedAt,
  hostPrograms,
  locatorAssertion,
  matcher,
  message,
  passed,
  quoted,
  type Result,
  type Run,
  row,
  specJobRig,
  threeFailed,
} from "./dispatch-spec-job-rig";

// The negative control's verdict of scripts/e2e/dispatch-spec-job.sh --expect-fail
// (lib/dispatch-spec-job-verdict.jq), through whole runs of the script against the rig's stand-ins
// (dispatch-spec-job-rig.ts), each over a report the row writes.
const { runScript } = specJobRig("dispatch-spec-job-verdict");
const host = hostGate({ programs: hostPrograms });

const valueAssertion = `Error: ${message}\n\n${esc}[2mexpect(${esc}[22m${esc}[31mreceived${esc}[39m${esc}[2m).${esc}[22mtoBe${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m) // Object.is equality${esc}[22m\n\nExpected: 2\nReceived: 1\n${quoted}`;
const thrown = `Error: ${message}\n    at openBox (/scratch/src/packages/dispatch/e2e/textarea-lists.ts:88:11)${quoted}`;
// What `expect.poll(…, { message })` writes when its value never matches: the message twice, as
// the poll and the matcher inside it each put it in front, then the matcher's line, the diff, and
// the call log of the poll's wait.
const pollAssertion = `Error: ${message}\n\n${message}\n\n${esc}[2mexpect(${esc}[22m${esc}[31mreceived${esc}[39m${esc}[2m).${esc}[22mtoMatchObject${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m)${esc}[22m\n\n- Expected  - 1\n+ Received  + 3\n\n  Object {\n-   "failed": Array [],\n+   "failed": Array [\n+     "shorter",\n+   ],\n  }\n\nCall Log:\n- Timeout 15000ms exceeded while waiting on the predicate\n${quoted}`;
const otherParagraphFirst = `Error: ${message}\n\nthe draft could not be read\n\nexpect(received).toBe(expected) // Object.is equality\n\nExpected: 2\nReceived: 1\n${quoted}`;
const setupAssertion = `Error: ${matcher.replace("toHaveValue", "toBeVisible")}\n\nLocator: getByRole('textbox')`;
const timedOut = "Test timeout of 30000ms exceeded.";
const held = `^Error: ${message}$`;

/** The lines of the negative control's verdict for each row of the report, by its place and
 *  title: `ok` or `AGAINST`. */
function controlLines(run: Run): Record<string, string> {
  const found: Record<string, string> = {};
  for (const line of run.lines) {
    const match =
      /^(ok|AGAINST) +\[chromium\] textarea-list-tab\.e2e\.ts:(\d+) comment › ([^:]+):/.exec(line);
    if (match) found[`${match[2]} ${match[3]}`] = match[1] as string;
  }
  return found;
}

const verdictOf = (row137: string) =>
  `[chromium] textarea-list-tab.e2e.ts:137 comment › bullet list keys: ${row137}`;
const against = (why: string) => `AGAINST ${verdictOf(why)}`;
const ok = (why: string) => `ok      ${verdictOf(why)}`;

/** A negative control over one failed row, `bullet list keys` at line 137, of OUTCOME and RESULTS:
 *  the script's exit and that row's verdict line. */
function control(
  id: string,
  outcome: string | undefined,
  results: Result[]
): { exit: number | null; line: string | undefined } {
  const run = runScript(id, ["--expect-fail", held], {
    status: 1,
    rows: [row("bullet list keys", 137, outcome, results)],
  });
  expectWholeRun(run);
  return { exit: run.exit, line: run.lines.find((line) => line.includes(verdictOf(""))) };
}

host.test(
  "e1: --expect-fail holds where Playwright exited 1 and each failed row failed first at an assertion whose first line the regex matches: exit 0",
  () => {
    const rows = [...threeFailed, row("ordered list keys", 206, "expected", passed)];
    const run = runScript("e1", ["--client", client, "--expect-fail", held], { status: 1, rows });
    expectWholeRun(run);
    expect({
      exit: run.exit,
      rows: controlLines(run),
      held: run.lines.some((line) => line.startsWith("the negative control held:")),
    }).toEqual({
      exit: 0,
      rows: {
        "137 bullet list keys": "ok",
        "160 numbered list keys": "ok",
        "183 task list keys": "ok",
        "206 ordered list keys": "ok",
      },
      held: true,
    });
  }
);

host.test(
  "e2: --expect-fail does not hold where the regex matches no failed row's first error: exit 1",
  () => {
    const run = runScript("e2", ["--expect-fail", "^Error: no row fails here$"], {
      status: 1,
      rows: threeFailed,
    });
    expectWholeRun(run);
    expect({ exit: run.exit, rows: controlLines(run) }).toEqual({
      exit: 1,
      rows: {
        "137 bullet list keys": "AGAINST",
        "160 numbered list keys": "AGAINST",
        "183 task list keys": "AGAINST",
      },
    });
  }
);

host.test(
  "e3: --expect-fail does not hold where a failed row failed first at no assertion, or at an assertion before the one the regex names: exit 1",
  () => {
    const rows = [
      ...threeFailed,
      row("slow list keys", 206, "unexpected", failedAt(timedOut)),
      row("setup list keys", 229, "unexpected", failedAt(setupAssertion)),
    ];
    const run = runScript("e3", ["--expect-fail", held], { status: 1, rows });
    expectWholeRun(run);
    expect({ exit: run.exit, rows: controlLines(run) }).toEqual({
      exit: 1,
      rows: {
        "137 bullet list keys": "ok",
        "160 numbered list keys": "ok",
        "183 task list keys": "ok",
        "206 slow list keys": "AGAINST",
        "229 setup list keys": "AGAINST",
      },
    });
  }
);

host.test("w3a: --expect-fail does not hold where a row was interrupted: exit 1", () => {
  expect(control("w3a", "skipped", [{ status: "interrupted", errors: [] }])).toEqual({
    exit: 1,
    line: against("was interrupted"),
  });
});

host.test("w3b: --expect-fail does not hold where a row was skipped: exit 1", () => {
  expect(control("w3b", "skipped", [{ status: "skipped", errors: [] }])).toEqual({
    exit: 1,
    line: against("was skipped"),
  });
});

host.test("w3c: --expect-fail does not hold where a row did not run: exit 1", () => {
  expect(control("w3c", "skipped", [])).toEqual({ exit: 1, line: against("did not run") });
});

host.test("w3d: --expect-fail does not hold where a row was flaky: exit 1", () => {
  expect(control("w3d", "flaky", [...failedAt(asserted), ...passed])).toEqual({
    exit: 1,
    line: against("was flaky"),
  });
});

host.test(
  "w1a: --expect-fail does not hold where the page crashed before the named assertion read the box: exit 1",
  () => {
    const crashed = locatorAssertion({ error: "Page crashed", log: ["Page crashed"] });
    expect(control("w1a", "unexpected", failedAt(crashed))).toEqual({
      exit: 1,
      line: against(
        "failed first at an assertion that ended on an error, not on the value it waited for: Error: Page crashed"
      ),
    });
  }
);

host.test(
  "w1b: --expect-fail does not hold where the page crashed after the named assertion read the box, which leaves no Timeout line: exit 1",
  () => {
    const crashed = locatorAssertion({ log: ['unexpected value "- a\\n"', "Page crashed"] });
    expect(control("w1b", "unexpected", failedAt(crashed))).toEqual({
      exit: 1,
      line: against(
        `failed first at an assertion of a locator or page that ended before its timeout: Error: ${message}`
      ),
    });
  }
);

host.test(
  "w1c: --expect-fail does not hold where the page closed during the named assertion: exit 1",
  () => {
    const closed = locatorAssertion({ error: "Target page, context or browser has been closed" });
    expect(control("w1c", "unexpected", failedAt(closed))).toEqual({
      exit: 1,
      line: against(
        "failed first at an assertion that ended on an error, not on the value it waited for: Error: Target page, context or browser has been closed"
      ),
    });
  }
);

host.test(
  "w1d: --expect-fail does not hold where the named assertion waited out its timeout for a box it never found: exit 1",
  () => {
    const missing = locatorAssertion({ timeout: true, error: "element(s) not found" });
    expect(control("w1d", "unexpected", failedAt(missing))).toEqual({
      exit: 1,
      line: against(
        "failed first at an assertion that ended on an error, not on the value it waited for: Error: element(s) not found"
      ),
    });
  }
);

host.test(
  "w1e: --expect-fail holds where the named assertion of a locator waited out its timeout on the box's value, and names that timeout: exit 0",
  () => {
    expect(control("w1e", "unexpected", failedAt(asserted))).toEqual({
      exit: 0,
      line: ok(
        `failed first at an assertion the regex matches, having waited out its timeout (Timeout: 15000ms): Error: ${message}`
      ),
    });
  }
);

host.test(
  "w1f: --expect-fail holds where the named assertion is of a value, which waits for nothing: exit 0",
  () => {
    expect(control("w1f", "unexpected", failedAt(valueAssertion))).toEqual({
      exit: 0,
      line: ok(`failed first at an assertion the regex matches: Error: ${message}`),
    });
  }
);

host.test(
  "w2: --expect-fail does not hold where a failed row's first error is a thrown error whose first line the regex matches, with no matcher line: exit 1",
  () => {
    expect(control("w2", "unexpected", failedAt(thrown))).toEqual({
      exit: 1,
      line: against(`failed first at no assertion: Error: ${message}`),
    });
  }
);

host.test(
  "w5: --expect-fail does not hold where a row timed out after a soft assertion the regex matches: exit 1",
  () => {
    const softThenTimeout: Result[] = [
      { status: "timedOut", errors: [{ message: asserted }, { message: timedOut }] },
    ];
    expect(control("w5", "unexpected", softThenTimeout)).toEqual({
      exit: 1,
      line: against("failed, and its last result ended timedOut, not failed"),
    });
  }
);

host.test(
  "w6: --expect-fail does not hold where a failed row's last result failed with no error at all: exit 1",
  () => {
    expect(control("w6", "unexpected", [{ status: "failed", errors: [] }])).toEqual({
      exit: 1,
      line: against("failed with no error in the report"),
    });
  }
);

host.test(
  "w7: --expect-fail does not hold where a row's test carries no outcome, though its result failed at an assertion the regex matches: exit 1",
  () => {
    // The report is the tested tree's own Playwright's, which may write a test with no outcome or
    // one other than the four Playwright 1.64 writes; the script reads a missing one as `none`.
    expect(control("w7", undefined, failedAt(asserted))).toEqual({
      exit: 1,
      line: against("has the outcome none"),
    });
  }
);

host.test(
  "w8: --expect-fail holds where the named assertion is a poll's, whose message stands twice before the matcher's line: exit 0",
  () => {
    expect(control("w8", "unexpected", failedAt(pollAssertion))).toEqual({
      exit: 0,
      line: ok(`failed first at an assertion the regex matches: Error: ${message}`),
    });
  }
);

host.test(
  "w9: --expect-fail does not hold where a paragraph other than the named message stands between the message and a matcher's line: exit 1",
  () => {
    expect(control("w9", "unexpected", failedAt(otherParagraphFirst))).toEqual({
      exit: 1,
      line: against(`failed first at no assertion: Error: ${message}`),
    });
  }
);

host.test("e5: --expect-fail does not hold where Playwright exited 0: exit 1", () => {
  const run = runScript("e5", ["--expect-fail", held], {
    status: 0,
    rows: [row("bullet list keys", 137, "expected", passed)],
  });
  expectWholeRun(run);
  expect({
    exit: run.exit,
    against: run.lines.includes("AGAINST Playwright exited 0, not 1"),
  }).toEqual({ exit: 1, against: true });
});

host.test(
  "e6: --expect-fail over a report of no row exits 2, and a regular expression jq does not read is refused before any call of kubectl",
  () => {
    const empty = runScript("e6-empty", ["--expect-fail", held], { status: 1, rows: [] });
    expectWholeRun(empty);
    expect({
      exit: empty.exit,
      nothingRan: empty.lines.some((line) => line.includes("with no row in its report")),
      named: empty.lines.some((line) => line.startsWith("expect fail:   ")),
    }).toEqual({ exit: 2, nothingRan: true, named: true });
    expectRefused(
      runScript("e6-regex", ["--expect-fail", "("]),
      /--expect-fail \[\(\] is no regular expression/
    );
  }
);
