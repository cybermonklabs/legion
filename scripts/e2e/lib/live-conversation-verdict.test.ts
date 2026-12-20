import { expect, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FailureClass, MAIN_HELD, type Report } from "./live-conversation-check";
import {
  mainViewFailures,
  OLD_CLIENTS_CONTROLS,
  OLD_CLIENTS_STEP2_CONTROLS,
  readControl,
  readStepTwoControl,
  runVerdict,
} from "./live-conversation-verdict";

const temporary = temporaryDirectories("live-conversation-verdict");

/** A report of `kind` with `failures`, each of `classes` of the class it names, as the check that
 *  pushed it recorded it. */
function reportOf(
  phase: string,
  baseline: Report["baseline"],
  kind: string,
  failures: string[],
  classes: Record<string, FailureClass> = {}
): Report {
  return {
    baseline,
    failures,
    failureClasses: classes,
    kind,
    operation: "inspect rendered thread",
    phase,
  };
}

test("main's view cannot stand as the drawing the head's is judged against where its page logged an error, its Dispatch refused what was asked of it, or its own reports say it saw nothing to draw", () => {
  const report = (kind: string, failures: string[], classes?: Record<string, FailureClass>) =>
    reportOf("Claude Code native inputs", "missing", kind, failures, classes);
  const recorded = [
    report(
      "model-facing attachment (date)",
      [
        "live: the baseline was expected to omit this native event",
        "reload replay: no matching frame",
      ],
      { "reload replay: no matching frame": "unseen" }
    ),
    report("settled conversation", ["the live observation did not settle"], {
      "the live observation did not settle": "unsettled",
    }),
    report("bridge RPC prompt", ["live: no observation"], { "live: no observation": "unseen" }),
    report("typed prompt", ["live: no native journal witness"], {
      "live: no native journal witness": "unseen",
    }),
  ];
  const request = (route: string, status: number) =>
    `level=INFO msg="dispatch: request" method=GET route=${route} status=${status}`;
  const refused = request("/api/v1/agents/{session_id}/stream/history", 500);
  const log = [request("/api/v1/agents/{session_id}/stream", 101), refused].join("\n");
  expect(mainViewFailures({ errors: ["socket error: closed"], recorded }, log)).toEqual([
    "main's view: socket error: closed",
    `main's Dispatch's log refused or failed: ${refused}`,
    "main's view: Claude Code native inputs / model-facing attachment (date): reload replay: no matching frame",
    "main's view: Claude Code native inputs / settled conversation: the live observation did not settle",
    "main's view: Claude Code native inputs / bridge RPC prompt: live: no observation",
    "main's view: Claude Code native inputs / typed prompt: live: no native journal witness",
  ]);
  // A failure of the baseline's expectation of what main drew is no reason.
  const drawnTwiceOver = report("hidden Envoy card", [
    "live: 2 matching rendered rows, expected one",
  ]);
  const quiet = log.split("\n")[0] ?? "";
  expect(mainViewFailures({ errors: [], recorded: [drawnTwiceOver] }, quiet)).toEqual([]);
  // The class its check recorded decides, not the words: a failure that saw nothing in other
  // words is a reason, and one in those words that its check gave no such class is none.
  const reworded = report("hidden Envoy card", ["live: the page drew nothing of it"], {
    "live: the page drew nothing of it": "unseen",
  });
  const unclassed = report("hidden Envoy card", ["live: no matching frame"]);
  expect(mainViewFailures({ errors: [], recorded: [reworded, unclassed] }, quiet)).toEqual([
    "main's view: Claude Code native inputs / hidden Envoy card: live: the page drew nothing of it",
  ]);
});

test("A run beside main's view whose main view drew no frame of a case, or never settled, ends an invalid proof with exit 2 and that reason among its failures", () => {
  const phase = "Claude Code native inputs";
  const report = (kind: string, failures: string[], classes?: Record<string, FailureClass>) =>
    reportOf(phase, "shown", kind, failures, classes);
  const cases = [report("model-facing attachment (date)", [])];
  const judged = (recorded: Report[]) =>
    runVerdict({
      cases,
      failures: [],
      browserErrors: [],
      main: { view: { errors: [], recorded }, log: "" },
      proves: "drawn as main draws",
    });
  expect(judged([report("model-facing attachment (date)", [])])).toEqual({
    verdict: "drawn as main draws",
    exitCode: 0,
    failures: [],
  });
  for (const [kind, failure, of] of [
    ["model-facing attachment (date)", "reload replay: no matching frame", "unseen"],
    ["settled conversation", "the live observation did not settle", "unsettled"],
  ] as const) {
    expect(judged([report(kind, [failure], { [failure]: of })])).toEqual({
      verdict: "invalid proof",
      exitCode: 2,
      failures: [`main's view: ${phase} / ${kind}: ${failure}`],
    });
  }
});

test("Beside main's view, a head whose cases fail where the run saw all it judged is drawn otherwise than main, exit 1, apart from a run that cannot stand, exit 2", () => {
  const phase = "Claude Code native inputs";
  const report = (kind: string, failures: string[], classes?: Record<string, FailureClass>) =>
    reportOf(phase, "shown", kind, failures, classes);
  const verdictOf = (cases: Report[], errors: string[], log: string | undefined) =>
    runVerdict({
      cases,
      failures: [],
      browserErrors: [],
      main: { view: { errors, recorded: [] }, log },
      proves: "drawn as main draws",
    });
  const judged = (cases: Report[]) => verdictOf(cases, [], "");
  const differs = "live: 1 matching rendered rows, where main's web draws 2";
  expect(judged([report("hidden Envoy card", [differs])])).toEqual({
    verdict: "drawn otherwise than main",
    exitCode: 1,
    failures: [],
  });
  // A read main's view drew otherwise meanwhile, or a case that saw nothing, proves nothing.
  const unseen = (failure: string) =>
    report("hidden Envoy card", [failure], { [failure]: "unseen" });
  for (const cases of [
    [report("hidden Envoy card", [differs]), report(MAIN_HELD, ["live: main's view drew…"])],
    [unseen("live: no matching frame")],
    [unseen("live: no native journal witness")],
    // The class its check recorded decides, not the words.
    [unseen("live: the page drew nothing of it")],
  ]) {
    expect(judged(cases).verdict).toBe("invalid proof");
  }
  expect(judged([report("hidden Envoy card", ["live: no matching frame"])]).verdict).toBe(
    "drawn otherwise than main"
  );
  // main's page errors leave the run invalid though the run stopped before it read main's log.
  expect(verdictOf([report("hidden Envoy card", [differs])], ["page crashed"], undefined)).toEqual({
    verdict: "invalid proof",
    exitCode: 2,
    failures: ["main's view: page crashed"],
  });
});

test("A control run passes, exit 3, only where it is drawn otherwise than main with the failure of the case its table names", async () => {
  const control = await readControl(OLD_CLIENTS_CONTROLS, "old-clients-step1-drops-envoy-notice");
  expect(existsSync(join(import.meta.dir, "..", "testdata", control.patch))).toBe(true);
  const goal = await readControl(OLD_CLIENTS_CONTROLS, "old-clients-step1-goal-mode-twice");
  expect(existsSync(join(import.meta.dir, "..", "testdata", goal.patch))).toBe(true);
  await expect(readControl(OLD_CLIENTS_CONTROLS, "no-such-control")).rejects.toThrow(
    "--control names one of old-clients-step1-drops-envoy-notice, old-clients-step1-goal-mode-twice"
  );
  // A table that gives a control another verdict, as one that would let an invalid or a passing
  // run pass on its failure line, is refused.
  for (const verdict of ["invalid proof", "drawn as main draws", "control failed as expected"]) {
    const loose = join(temporary(), "controls.json");
    writeFileSync(loose, JSON.stringify({ loose: { ...control, name: undefined, verdict } }));
    await expect(readControl(loose, "loose")).rejects.toThrow(
      `${loose} gives loose the verdict ${JSON.stringify(verdict)}, where a control's is "drawn otherwise than main"`
    );
  }
  const [phase, kind] = control.case.split(" / ");
  const card = (failures: string[]): Report => ({
    baseline: "missing",
    failures,
    kind: kind ?? "",
    operation: "Pi /conversation-context and @file input",
    phase: phase ?? "",
  });
  const judged = (cases: Report[], errors: string[] = []) =>
    runVerdict({
      cases,
      failures: [],
      browserErrors: [],
      main: { view: { errors, recorded: [] }, log: "" },
      proves: "drawn as main draws",
      control,
    });
  const passed = judged([card([control.failure, "live: row 1 of 2: drawn at 8"])]);
  expect(passed).toEqual({ verdict: "control failed as expected", exitCode: 3, failures: [] });
  const missed = `the control ${control.name} (${control.patch}) did not end drawn otherwise than main with ${control.case}: ${control.failure}`;
  // A control whose main view broke, one that fails for another reason, and one that passes.
  for (const [cases, errors] of [
    [[card([control.failure])], ["page crashed"]],
    [[card(["live: drawn in other words than main's web draws"])], []],
    [[card([])], []],
  ] as const) {
    const result = judged([...cases], [...errors]);
    expect(result.verdict).toBe("invalid proof");
    expect(result.exitCode).toBe(2);
    expect(result.failures).toContain(missed);
  }
});

test("A step-2 controls table names each control's patch, the verdict invalid proof and exit 2, and each report that must fail with the failures it must hold, and refuses any other verdict or exit and a row that names no such report", async () => {
  const name = "old-clients-step2-no-failed-reply-notice";
  const control = await readStepTwoControl(OLD_CLIENTS_STEP2_CONTROLS, name);
  expect(existsSync(join(import.meta.dir, "..", "testdata", control.patch))).toBe(true);
  expect(control.verdict).toBe("invalid proof");
  expect(control.exit).toBe(2);
  await expect(readStepTwoControl(OLD_CLIENTS_STEP2_CONTROLS, "no-such-control")).rejects.toThrow(
    `--control names one of ${name}, the controls ${OLD_CLIENTS_STEP2_CONTROLS} holds`
  );
  const row = {
    patch: control.patch,
    verdict: control.verdict,
    exit: control.exit,
    cases: control.cases,
  };
  const refused = async (changed: Record<string, unknown>, reason: string) => {
    const table = join(temporary(), "controls.json");
    writeFileSync(table, JSON.stringify({ changed: { ...row, ...changed } }));
    await expect(readStepTwoControl(table, "changed")).rejects.toThrow(
      `${table} gives changed ${reason}`
    );
  };
  const verdictAndExit = (verdict: unknown, exit: unknown) =>
    `the verdict ${JSON.stringify(verdict)} and the exit ${JSON.stringify(exit)}, where a step-2 control's are "invalid proof" and 2`;
  // A passing run, one drawn otherwise than main's view, which step 2 has none of, and an exit
  // that is not the verdict's would let the wrong run pass.
  for (const [verdict, exit] of [
    ["head passed", 0],
    ["drawn otherwise than main", 1],
    ["control failed as expected", 3],
    ["invalid proof", 3],
    ["invalid proof", "2"],
  ] as const) {
    await refused({ verdict, exit }, verdictAndExit(verdict, exit));
  }
  const noReport = "no report that must fail, or one with no failure it must hold";
  for (const cases of [
    {},
    { "Oh My Pi continuation / failed-reply notice": [] },
    { a: [1] },
    { a: "x" },
  ]) {
    await refused({ cases }, noReport);
  }
});

test("A step-2 control run passes, exit 3, only where it ends invalid proof, exit 2, by each failure its table names and no other report's, with no failure of the run's own and no browser error", async () => {
  const control = await readStepTwoControl(
    OLD_CLIENTS_STEP2_CONTROLS,
    "old-clients-step2-no-failed-reply-notice"
  );
  // Each named report with its named failures and, as the checker gives them, more of its own.
  const named = Object.entries(control.cases).map(([report, lines]) => {
    const [phase = "", kind = ""] = report.split(" / ");
    return reportOf(phase, "missing", kind, [...lines, "live: no matching frame"], {
      "live: no matching frame": "unseen",
    });
  });
  const passing = reportOf("Oh My Pi continuation", "missing", "continuation reminder", []);
  const judged = (
    cases: Report[],
    {
      failures = [],
      errors = [],
      main,
    }: { failures?: string[]; errors?: string[]; main?: boolean } = {}
  ) =>
    runVerdict({
      cases,
      failures,
      browserErrors: errors,
      ...(main === true && { main: { view: { errors: [], recorded: [] }, log: "" } }),
      proves: main === true ? "drawn as main draws" : "head passed",
      control,
    });
  expect(judged([passing, ...named])).toEqual({
    verdict: "control failed as expected",
    exitCode: 3,
    failures: [],
  });
  const missed = `the control ${control.name} (${control.patch}) did not end invalid proof, exit 2, by the failures its table names alone`;
  const [first, ...rest] = named;
  if (first === undefined) throw new Error("the table names no report");
  const firstName = `${first.phase} / ${first.kind}`;
  const [firstLine] = control.cases[firstName] ?? [];
  const unclean = `the control ${control.name}: the run failed on its own or its page logged an error`;
  for (const [result, failures] of [
    // A named report that fails in other words than its table names.
    [
      judged([
        { ...first, failures: first.failures.filter((line) => line !== firstLine) },
        ...rest,
      ]),
      [missed, `the control ${control.name}: no failure ${firstName}: ${firstLine}`],
    ],
    // Another report fails beside the named ones.
    [
      judged([
        { ...passing, failures: ["live: 0 matching rendered rows, expected one"] },
        ...named,
      ]),
      [
        missed,
        `the control ${control.name}: Oh My Pi continuation / continuation reminder failed, which its table does not name`,
      ],
    ],
    // The run failed on its own, or its page logged an error.
    [
      judged([passing, ...named], { failures: ["Dispatch's log refused or failed: status=500"] }),
      ["Dispatch's log refused or failed: status=500", missed, unclean],
    ],
    [judged([passing, ...named], { errors: ["page crashed"] }), [missed, unclean]],
    // Another verdict: beside main's view, which a step-2 run has none of, the reports, none of
    // which saw nothing, are drawn otherwise than main.
    [
      judged([passing, ...named.map((item) => ({ ...item, failureClasses: {} }))], { main: true }),
      [missed],
    ],
    // The patched plugins changed nothing.
    [
      judged([passing]),
      [
        missed,
        ...Object.entries(control.cases).flatMap(([report, lines]) =>
          lines.map((line) => `the control ${control.name}: no failure ${report}: ${line}`)
        ),
      ],
    ],
  ] as const) {
    expect(result.verdict).toBe("invalid proof");
    expect(result.exitCode).toBe(2);
    expect(result.failures).toEqual([...failures]);
  }
  // A control whose exit is not its verdict's, which no run of it ends with.
  const otherExit = runVerdict({
    cases: [passing, ...named],
    failures: [],
    browserErrors: [],
    proves: "head passed",
    control: { ...control, exit: 3 },
  });
  expect(otherExit.verdict).toBe("invalid proof");
  expect(otherExit.failures[0]).toContain("did not end invalid proof, exit 3");
});
