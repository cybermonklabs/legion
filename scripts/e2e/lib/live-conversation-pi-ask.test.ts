import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { FormQuestion } from "./live-conversation-browser";
import type { Failure, Report } from "./live-conversation-check";
import {
  type AskPage,
  askMainViewFailures,
  askPageProblems,
  askPageReport,
  piAskPhases,
} from "./live-conversation-pi-ask";
import { startPiTerminal } from "./live-conversation-pi-terminal";
import { PAGE_ROWS } from "./live-conversation-reference";
import { runVerdict } from "./live-conversation-verdict";

const temporary = temporaryDirectories("live-conversation-pi-ask");

const report = (phase: string, kind: string, failures: string[] = []): Report => ({
  baseline: "shown",
  failures,
  kind,
  operation: "inspect rendered thread",
  phase,
  ...(failures.length === 0 && { verdict: "shown" as const }),
});

/** The verdict of a `--pi-ask` run whose head's cases are `cases` beside main's view `recorded`,
 *  with the driver's own failures `failures`. */
const verdict = (cases: Report[], recorded: Report[], failures: string[]) =>
  runVerdict({
    cases,
    failures,
    browserErrors: [],
    main: { view: { errors: [], recorded }, log: "" },
    proves: "drawn as main draws",
  });

test("A --pi-ask run whose main's view holds no case of the ask is invalid proof: no case of its phases, or only the page's own report of them", () => {
  const head = [report(piAskPhases.open, "ask call")];
  for (const recorded of [
    [report("Oh My Pi native inputs", "hidden Envoy card")],
    [report(piAskPhases.open, PAGE_ROWS), report(piAskPhases.answered, PAGE_ROWS)],
  ]) {
    const failures = askMainViewFailures(recorded);
    expect(failures).toEqual([
      "main's view holds no case of Oh My Pi terminal ask, main's plugin, so the run proves nothing of the ask",
    ]);
    expect(verdict(head, recorded, failures)).toEqual({
      verdict: "invalid proof",
      exitCode: 2,
      failures,
    });
  }
});

test("A --pi-ask run whose main's view fails a case of the ask is invalid proof, naming each failure, though the head draws it as main draws", () => {
  const recorded = [
    report(piAskPhases.open, "ask call", ["live: card name", "reload replay: card name"]),
    report(piAskPhases.answered, "ask result"),
  ];
  const failures = askMainViewFailures(recorded);
  expect(failures).toEqual([
    "main's view of the ask fails: Oh My Pi terminal ask, main's plugin, form open / ask call: live: card name",
    "main's view of the ask fails: Oh My Pi terminal ask, main's plugin, form open / ask call: reload replay: card name",
  ]);
  const head = [report(piAskPhases.open, "ask call"), report(piAskPhases.answered, "ask result")];
  expect(verdict(head, recorded, failures).verdict).toBe("invalid proof");
});

test("A --pi-ask run whose main's view draws every case of the ask cleanly is judged as any run beside main's, whatever main's view of another phase fails", () => {
  const recorded = [
    report(piAskPhases.open, "ask call"),
    report(piAskPhases.answered, "ask result"),
    report(piAskPhases.answered, PAGE_ROWS, ["live: no frame of row a1"]),
    report("Oh My Pi native inputs", "hidden Envoy card", [
      "live: 1 matching rendered rows, expected 2",
    ]),
  ];
  expect(askMainViewFailures(recorded)).toEqual([]);
  const clean = [report(piAskPhases.open, "ask call")];
  const drawnOtherwise = [report(piAskPhases.open, "ask call", ["live: card name"])];
  for (const [head, expected] of [
    [clean, "drawn as main draws"],
    [drawnOtherwise, "drawn otherwise than main"],
  ] as const) {
    const judged = verdict([...head], recorded, askMainViewFailures(recorded));
    expect(judged).toEqual(verdict([...head], recorded, []));
    expect(judged.verdict).toBe(expected);
  }
});

/** The questions of the ask the page readings read, and the page of an open ask whose every
 *  call the head draws as the session holds it. */
const asked: FormQuestion[] = [
  { question: "Which colour?", choices: ["Red", "Blue"] },
  { question: "Which size?", choices: ["Small", "Large"] },
];
const card = (status: string) => ({ status, state: null, text: "" });
const notice = "Which colour? Red Blue Which size? Small Large";
const open: AskPage = {
  ask: card("pending"),
  fail: card("failed"),
  questions: ["another notice", notice],
  thread: "",
};
const held = { failed: true, answered: false };

test("The head's page reading of the ask fails where the page draws the failing call other than failed, the open ask with no question notice of its every question and choice or as finished, or the answered ask other than completed", () => {
  const said = (problems: Failure[]) => problems.map(({ text }) => text);
  const answered: AskPage = { ...open, ask: card("completed"), questions: [] };
  expect(askPageProblems(open, held, true, asked)).toEqual([]);
  expect(askPageProblems(answered, { ...held, answered: true }, false, asked)).toEqual([]);
  expect(said(askPageProblems({ ...open, fail: null, ask: null }, held, true, asked))).toEqual([
    "the failing bash call has no card on the head's page",
    "the ask call has no card on the head's page",
  ]);
  expect(said(askPageProblems({ ...open, fail: card("completed") }, held, true, asked))).toEqual([
    "the failing bash call is drawn completed, not failed",
  ]);
  const noNotice =
    "no question notice on the head's page holds the open ask's questions and choices";
  expect(said(askPageProblems({ ...open, questions: [] }, held, true, asked))).toEqual([noNotice]);
  expect(
    said(askPageProblems({ ...open, questions: [notice.replace("Large", "")] }, held, true, asked))
  ).toEqual([noNotice]);
  for (const status of ["completed", "failed"]) {
    expect(said(askPageProblems({ ...open, ask: card(status) }, held, true, asked))).toEqual([
      `the open ask is drawn ${status}`,
    ]);
  }
  expect(
    said(
      askPageProblems(
        { ...answered, ask: card("pending") },
        { ...held, answered: true },
        false,
        asked
      )
    )
  ).toEqual(["the answered ask is drawn pending, not completed"]);
});

test("A page reading of the ask that fails on what the session holds is unseen, so the run beside main's view is invalid proof, and one that fails on what the page draws is drawn otherwise than main", () => {
  const recorded = [
    report(piAskPhases.open, "ask call"),
    report(piAskPhases.answered, "ask result"),
  ];
  const stage = "form open, as checked";
  const sessionFacts = askPageReport(
    stage,
    askPageProblems(open, { failed: false, answered: true }, true, asked),
    {}
  );
  const facts = [
    "the session holds no failed result of the failing bash call",
    "the ask's form was answered before this reading",
  ];
  expect(sessionFacts.failures).toEqual(facts);
  expect(sessionFacts.failureClasses).toEqual(
    Object.fromEntries(facts.map((fact) => [fact, "unseen"]))
  );
  expect(verdict([sessionFacts], recorded, [])).toEqual({
    verdict: "invalid proof",
    exitCode: 2,
    failures: [],
  });
  const drawnFault = askPageReport(
    stage,
    askPageProblems({ ...open, fail: card("completed") }, held, true, asked),
    {}
  );
  expect(drawnFault.failureClasses).toBeUndefined();
  expect(verdict([drawnFault], recorded, []).verdict).toBe("drawn otherwise than main");
});

test("An interactive Oh My Pi runs its built-in tools only where it is started with them", async () => {
  const directory = temporary();
  const written = join(directory, "arguments");
  // Oh My Pi's stand-in records its arguments, then draws the model's name, which the terminal
  // waits for before it counts as started, and runs until it is stopped.
  const omp = join(directory, "omp");
  writeFileSync(
    omp,
    `#!/bin/sh\nprintf '%s\\n' "$@" > '${written}'\nprintf 'Haiku\\n'\nexec tail -f /dev/null\n`,
    { mode: 0o755 }
  );
  const envoyConfig = join(directory, "envoy.json");
  writeFileSync(envoyConfig, "{}\n");
  const started = async (tools?: boolean) => {
    const terminal = await startPiTerminal({
      scratch: directory,
      omp,
      plugin: join(directory, "envoy.js"),
      envoyConfig,
      provider: { url: "http://127.0.0.1:9", key: "key", model: "claude-haiku-4-5" },
      signal: AbortSignal.timeout(60_000),
      ...(tools !== undefined && { tools }),
    });
    await terminal.stop();
    return readFileSync(written, "utf8").split("\n");
  };
  expect(await started()).toContain("--no-tools");
  expect(await started(false)).toContain("--no-tools");
  expect(await started(true)).not.toContain("--no-tools");
});
