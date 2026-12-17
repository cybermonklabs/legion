// The backtest's judge: one tool-less run per case in a home of its own, and the reading of its
// answer that decides whether the answer is scored.
import { readJudgeAnswer } from "../owner-proxy/graph/answer.ts";
import {
  answerOf,
  checkJudge,
  isolationFault,
  type JudgeRequest,
  type JudgeRun,
  prepareJudgeHome,
  runJudge,
} from "../owner-proxy/graph/judge.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "../owner-proxy/graph/listing.ts";
import { OUTCOMES, type Outcome } from "../owner-proxy/graph/outcome.ts";

/** Why a judge's answer is left out of the score. */
export type Exclusion = "contaminated" | "toolsUnknown" | "unpriced" | "failed" | "refused";

/** What one backtest judge answered, and why its answer is not scored when it is not. */
export interface JudgeAnswer {
  verdict: Outcome | null;
  text: string;
  excluded: { as: Exclusion; why: string } | null;
  /** Each model that answered, as the judge's stream names it. */
  models: string[];
}

/**
 * The judge's answer, left out when `isolationFault` names the run: as contaminated for a tool
 * called or offered or an advisor, as tools unknown when its stream showed no tool list, as
 * unpriced for a model call with no price; and as failed when the run failed, since a failed run
 * shows no tool list.
 */
export function judgeAnswerOf(run: JudgeRun): JudgeAnswer {
  const verdict = answerOf(run.text)?.verdict;
  const fault = isolationFault(run);
  const showedTools = run.tools.length > 0 || (run.declared ?? []).length > 0 || run.advisor > 0;
  let excluded: JudgeAnswer["excluded"] = null;
  if (fault !== null && showedTools) excluded = { as: "contaminated", why: fault };
  else if (run.failure !== null) excluded = { as: "failed", why: run.failure };
  else if (fault !== null) {
    // isolationFault checks the tool list before prices, so with a list shown the fault is a price.
    excluded = { as: run.declared === null ? "toolsUnknown" : "unpriced", why: fault };
  }
  return {
    verdict: OUTCOMES.find((outcome) => outcome === verdict) ?? null,
    text: run.text,
    excluded,
    models: run.models,
  };
}

/**
 * Why the shadow runner would refuse a judge's answer and enter a retry instead of a final entry,
 * or null when it would take its act, serve its needs, or read it as a reversal or no act. The
 * reading is the runner's own (`readJudgeAnswer`), so the two refuse the same answers. A null
 * verdict chooses no act, which the backtest scores as `none`.
 */
export function refusalOf(
  answer: JudgeAnswer,
  item: string,
  recordsProject: string
): string | null {
  const read = readJudgeAnswer(answer.text, item, recordsProject);
  return read.kind === "refused" ? read.reason : null;
}

/** One case's judge: `home`, the case's own, gets only the models file and the overlay. */
export async function caseJudgeRequest(input: {
  omp: string;
  dir: string;
  home: string;
  model: string;
  modelsFile: string | null;
}): Promise<JudgeRequest> {
  const settings = await prepareJudgeHome(input.home, input.modelsFile);
  return { omp: input.omp, dir: input.dir, home: input.home, settings, model: input.model };
}

/** The answer of a judge that could not run, which is counted as failed, never scored. */
export function failedAnswer(why: string): JudgeAnswer {
  return { verdict: null, text: "", excluded: { as: "failed", why }, models: [] };
}

/** Runs one case's judge, once its effective settings show no advisor and no memory. */
export async function askPacketJudge(request: JudgeRequest, prompt: string): Promise<JudgeAnswer> {
  const settings = await checkJudge(request);
  if (settings !== null) return failedAnswer(`the judge is not isolated: ${settings}`);
  return judgeAnswerOf(await runJudge(request, prompt, GRAPH_JUDGE_LIMIT_MS));
}

/** One case as the backtest gives it to its judge: the packet `dir`, inside the case's own `home`. */
export interface CaseJudgeCall {
  dir: string;
  home: string;
  prompt: string;
  model: string;
}

interface JudgeSetup {
  omp: string;
  modelsFile: string | null;
}

/**
 * The backtest's judge. `setup` finds the omp and the operator's models file at the first case
 * only; when it fails, each case's answer is failed, never scored.
 */
export function caseJudge(
  setup: () => Promise<JudgeSetup>
): (call: CaseJudgeCall) => Promise<JudgeAnswer> {
  let judgeSetup: Promise<JudgeSetup> | null = null;
  return async ({ dir, home, prompt, model }) => {
    judgeSetup ??= setup();
    let found: JudgeSetup;
    try {
      found = await judgeSetup;
    } catch (error) {
      return failedAnswer(String(error));
    }
    return askPacketJudge(await caseJudgeRequest({ ...found, dir, home, model }), prompt);
  };
}
