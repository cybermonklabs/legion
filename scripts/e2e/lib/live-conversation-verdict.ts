import { readFile } from "node:fs/promises";
import { join } from "node:path";
import type { ConversationPage } from "./live-conversation-browser";
import {
  dispatchLogRefusals,
  failuresOf,
  type HistoryProbeRecord,
  historyProbeErrorsLogged,
  MAIN_HELD,
  type Report,
} from "./live-conversation-check";
import type { UnjudgedWords } from "./live-conversation-reference";
import { fields } from "./live-conversation-runtime";

function unjudgedLine(
  { phase, kind }: Pick<Report, "phase" | "kind">,
  { when, row, of, main, head }: UnjudgedWords
): string {
  const side = ({ frame, words }: UnjudgedWords["main"]) =>
    `${frame ?? "no frame"} ${JSON.stringify(words)}`;
  return `Words not compared: ${phase} / ${kind}, ${when}, row ${row} of ${of}: main ${side(main)} | head ${side(head)}`;
}

export function reportLines(item: Report, expectation: string): string[] {
  return [
    `${item.verdict ?? "FAIL"} ${item.phase} / ${item.kind}${expectation}`,
    ...item.failures.map((failure) => `  ${failure}`),
    ...(item.mainFailsToo ?? []).map((both) => `  main fails this check too: ${both}`),
    ...(item.notJudged ?? []).map((failure) => `  not judged, main's view held still: ${failure}`),
    ...(item.wordsNotCompared ?? []).map((pair) => unjudgedLine(item, pair)),
  ];
}

export function historyProbeExcused(page: Omit<HistoryProbeRecord, "session">): boolean {
  return (
    page.errors.length === page.historyProbeErrors.length &&
    page.historyProbeErrors.length === historyProbeErrorsLogged(page.historyProbeResponses) &&
    page.historyProbeFailures.length === 0 &&
    page.historyProbeResponses.every(
      ({ status }) => status === 409 || (status >= 200 && status < 300)
    )
  );
}

export function mainViewFailures(
  view: Pick<ConversationPage, "errors" | "recorded">,
  log: string
): string[] {
  return [
    ...view.errors.map((error) => `main's view: ${error}`),
    ...dispatchLogRefusals(log).map((line) => `main's Dispatch's log refused or failed: ${line}`),
    ...view.recorded.flatMap((report) =>
      failuresOf(report, "unseen", "unsettled").map(
        (failure) => `main's view: ${report.phase} / ${report.kind}: ${failure}`
      )
    ),
  ];
}

export type RunProof =
  | "drawn as main draws"
  | "negative control proved"
  | "reference recorded"
  | "head passed";

export type Verdict =
  | RunProof
  | "drawn otherwise than main"
  | "control failed as expected"
  | "invalid proof";

const exitCodes: Record<Verdict, number> = {
  "drawn as main draws": 0,
  "reference recorded": 0,
  "head passed": 0,
  "negative control proved": 1,
  "drawn otherwise than main": 1,
  "invalid proof": 2,
  "control failed as expected": 3,
};

export type StepOneControl = {
  step: 1;
  name: string;
  patch: string;
  piAsk: boolean;
  verdict: "drawn otherwise than main";
  case: string;
  failure: string;
};

export type StepTwoControl = {
  step: 2;
  name: string;
  patch: string;
  verdict: "invalid proof";
  exit: number;
  cases: Record<string, string[]>;
};

export type Control = StepOneControl | StepTwoControl;

export const OLD_CLIENTS_CONTROLS = join(
  import.meta.dir,
  "..",
  "testdata",
  "old-clients-step1-controls.json"
);

export const OLD_CLIENTS_STEP2_CONTROLS = join(
  import.meta.dir,
  "..",
  "testdata",
  "old-clients-step2-controls.json"
);

export async function readControl(path: string, name: string): Promise<StepOneControl> {
  const table = fields(JSON.parse(await readFile(path, "utf8")));
  const { patch, piAsk = false, verdict, case: named, failure } = fields(table[name]);
  if (typeof patch !== "string" || typeof named !== "string" || typeof failure !== "string") {
    throw new Error(
      `--control names one of ${Object.keys(table).join(", ")}, the controls ${path} holds`
    );
  }
  if (typeof piAsk !== "boolean") {
    throw new Error(
      `${path} gives ${name} the piAsk ${JSON.stringify(piAsk)}, where a control's is true, false or left out`
    );
  }
  if (verdict !== "drawn otherwise than main") {
    throw new Error(
      `${path} gives ${name} the verdict ${JSON.stringify(verdict)}, where a control's is "drawn otherwise than main"`
    );
  }
  return { step: 1, name, patch, piAsk, verdict, case: named, failure };
}

export async function readStepTwoControl(path: string, name: string): Promise<StepTwoControl> {
  const table = fields(JSON.parse(await readFile(path, "utf8")));
  const { patch, verdict, exit, cases } = fields(table[name]);
  if (typeof patch !== "string") {
    throw new Error(
      `--control names one of ${Object.keys(table).join(", ")}, the controls ${path} holds`
    );
  }
  if (verdict !== "invalid proof" || exit !== exitCodes[verdict]) {
    throw new Error(
      `${path} gives ${name} the verdict ${JSON.stringify(verdict)} and the exit ${JSON.stringify(exit)}, where a step-2 control's are "invalid proof" and ${exitCodes["invalid proof"]}`
    );
  }
  const named = Object.entries(fields(cases));
  if (
    named.length === 0 ||
    named.some(
      ([, lines]) =>
        !Array.isArray(lines) ||
        lines.length === 0 ||
        lines.some((line) => typeof line !== "string")
    )
  ) {
    throw new Error(
      `${path} gives ${name} no report that must fail, or one with no failure it must hold`
    );
  }
  return {
    step: 2,
    name,
    patch,
    verdict,
    exit: exitCodes[verdict],
    cases: Object.fromEntries(named) as Record<string, string[]>,
  };
}

function controlMisses(
  control: Control,
  verdict: Verdict,
  cases: readonly Report[],
  clean: boolean
): string[] {
  const of = (item: Report) => `${item.phase} / ${item.kind}`;
  if (control.step === 1) {
    const named = cases.some(
      (item) => of(item) === control.case && item.failures.includes(control.failure)
    );
    return verdict === control.verdict && named
      ? []
      : [
          `the control ${control.name} (${control.patch}) did not end ${control.verdict} with ${control.case}: ${control.failure}`,
        ];
  }
  const lacked = Object.entries(control.cases).flatMap(([name, lines]) =>
    lines
      .filter((line) => !cases.some((item) => of(item) === name && item.failures.includes(line)))
      .map((line) => `${name}: ${line}`)
  );
  const named = Object.keys(control.cases);
  const others = cases
    .filter((item) => item.failures.length > 0 && !named.includes(of(item)))
    .map(of);
  if (
    verdict === control.verdict &&
    exitCodes[verdict] === control.exit &&
    clean &&
    lacked.length === 0 &&
    others.length === 0
  ) {
    return [];
  }
  return [
    `the control ${control.name} (${control.patch}) did not end ${control.verdict}, exit ${control.exit}, by the failures its table names alone`,
    ...lacked.map((line) => `the control ${control.name}: no failure ${line}`),
    ...others.map(
      (name) => `the control ${control.name}: ${name} failed, which its table does not name`
    ),
    ...(clean
      ? []
      : [`the control ${control.name}: the run failed on its own or its page logged an error`]),
  ];
}

export function runVerdict({
  cases,
  failures,
  browserErrors,
  excused,
  main,
  proves,
  control,
}: {
  cases: readonly Report[];
  failures: readonly string[];
  browserErrors: readonly string[];
  excused?: Omit<HistoryProbeRecord, "session" | "errors">;
  main?: { view: Pick<ConversationPage, "errors" | "recorded">; log: string | undefined };
  proves: RunProof;
  control?: Control;
}): { verdict: Verdict; exitCode: number; failures: string[] } {
  const all = [
    ...failures,
    ...(main === undefined ? [] : mainViewFailures(main.view, main.log ?? "")),
  ];
  const browserHeld =
    excused === undefined
      ? browserErrors.length === 0
      : historyProbeExcused({ errors: [...browserErrors], ...excused });
  const failed = cases.filter((item) => item.failures.length > 0);
  const drawnOtherwise =
    main !== undefined &&
    failed.every((item) => item.kind !== MAIN_HELD && failuresOf(item, "unseen").length === 0);
  const verdict: Verdict =
    cases.length === 0 || !browserHeld || all.length > 0
      ? "invalid proof"
      : failed.length === 0
        ? proves
        : drawnOtherwise
          ? "drawn otherwise than main"
          : "invalid proof";
  if (control === undefined) return { verdict, exitCode: exitCodes[verdict], failures: all };
  const misses = controlMisses(control, verdict, cases, browserHeld && all.length === 0);
  if (misses.length === 0) {
    return {
      verdict: "control failed as expected",
      exitCode: exitCodes["control failed as expected"],
      failures: all,
    };
  }
  return {
    verdict: "invalid proof",
    exitCode: exitCodes["invalid proof"],
    failures: [...all, ...misses],
  };
}
