// A run's verdict and the lines of its log: what the run proves (`runVerdict`), why `main`'s view
// cannot stand beside the head's (`mainViewFailures`), the history probe's answers a run may hold
// (`historyProbeExcused`), the controls of c-old-clients step 1 (`readControl`), and each case's
// lines (`reportLines`).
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

/** The line of the run's log that shows a pair of rows whose words are not compared. */
function unjudgedLine(
  { phase, kind }: Pick<Report, "phase" | "kind">,
  { when, row, of, main, head }: UnjudgedWords
): string {
  const side = ({ frame, words }: UnjudgedWords["main"]) =>
    `${frame ?? "no frame"} ${JSON.stringify(words)}`;
  return `Words not compared: ${phase} / ${kind}, ${when}, row ${row} of ${of}: main ${side(main)} | head ${side(head)}`;
}

/**
 * The lines of the run's log for a case's report: its verdict, with `expectation` beside it, each
 * failure, each check of its own that `main`'s view fails the same way (`mainFailsToo`), each
 * failure of an observation `main`'s view drew otherwise meanwhile (`notJudged`), and each pair
 * whose words the run did not compare (`unjudgedLine`).
 */
export function reportLines(item: Report, expectation: string): string[] {
  return [
    `${item.verdict ?? "FAIL"} ${item.phase} / ${item.kind}${expectation}`,
    ...item.failures.map((failure) => `  ${failure}`),
    ...(item.mainFailsToo ?? []).map((both) => `  main fails this check too: ${both}`),
    ...(item.notJudged ?? []).map((failure) => `  not judged, main's view held still: ${failure}`),
    ...(item.wordsNotCompared ?? []).map((pair) => unjudgedLine(item, pair)),
  ];
}

/**
 * Whether every browser error of `page` is a 409 answer to its history support probe, which an
 * older web sends and its Dispatch answers 409 for a session with no history responder: every
 * error at the probe's address, as many as the probe's answers Chromium logs, every answer a 409
 * or a 2xx, and no probe request failed, whether or not Chromium logged it. The address alone
 * excuses nothing: a probe answered 400, 403 or 500, a failed probe, a page error or any other
 * error excuses none.
 */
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

/**
 * Why `main`'s view of the same sessions (`view`) cannot stand as the drawing the head's view is
 * judged against: each console error of its page, each line of its Dispatch's log (`log`) that
 * refuses or fails what was asked of it (`dispatchLogRefusals`), and each failure of its own
 * reports that says it saw nothing to draw or never settled (`FailureClass` `unseen` and
 * `unsettled`), rather than that `main` breaks the baseline's expectation of what it drew.
 */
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

/** What a run that holds no failure proves. */
export type RunProof =
  | "drawn as main draws"
  | "negative control proved"
  | "reference recorded"
  | "head passed";

/** A run's verdict: what it proves, that the head's view drew otherwise than `main`'s, that a
 *  control failed as its table names (`Control`), or that the run proves nothing. */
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

/** A control of a step (`--control`): its patch, and the verdict and the failure of one case
 *  (`<phase> / <kind>`) a run of the patched web must end with: a control's patch draws otherwise
 *  than `main`, so no other verdict is a control's. `piAsk` where the case is one of the Oh My Pi
 *  ask's (`--pi-ask`), whose run alone holds it. */
export type Control = {
  name: string;
  patch: string;
  piAsk: boolean;
  verdict: "drawn otherwise than main";
  case: string;
  failure: string;
};

/** The controls of c-old-clients step 1, by name. */
export const OLD_CLIENTS_CONTROLS = join(
  import.meta.dir,
  "..",
  "testdata",
  "old-clients-step1-controls.json"
);

/** The control `name` of the table at `path` (`OLD_CLIENTS_CONTROLS`), or why there is none. */
export async function readControl(path: string, name: string): Promise<Control> {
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
  return { name, patch, piAsk, verdict, case: named, failure };
}

/**
 * A run's verdict and exit status: what it proves (`proves`) where every case passed, it holds no
 * failure of its own (`failures`), and its page logged no browser error, or only the history
 * probe's answers that `historyProbeExcused` excuses where the run may hold them (`excused`).
 * Beside `main`'s view (`main`), each reason that view cannot stand (`mainViewFailures`, its
 * Dispatch's log read as empty where the run stopped before it read it) is one more failure, and
 * a head whose cases fail where the run saw all it judged is drawn otherwise than `main`; a read
 * `main`'s view drew otherwise meanwhile (`MAIN_HELD`) or a case that saw nothing
 * (`FailureClass` `unseen`) leaves the run invalid. A control's run (`control`) passes only with
 * the verdict and the failure of its case its table names, and is invalid otherwise. `failures`
 * comes back with those reasons added.
 */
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
  const named = cases.some(
    (item) =>
      `${item.phase} / ${item.kind}` === control.case && item.failures.includes(control.failure)
  );
  if (verdict === control.verdict && named) {
    return {
      verdict: "control failed as expected",
      exitCode: exitCodes["control failed as expected"],
      failures: all,
    };
  }
  return {
    verdict: "invalid proof",
    exitCode: exitCodes["invalid proof"],
    failures: [
      ...all,
      `the control ${control.name} (${control.patch}) did not end ${control.verdict} with ${control.case}: ${control.failure}`,
    ],
  };
}
