import { readJudgeAnswer } from "../../skills/owner-proxy/scripts/kinds/graph-items/answer.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "../../skills/owner-proxy/scripts/kinds/graph-items/listing.ts";
import {
  OUTCOMES,
  type Outcome,
} from "../../skills/owner-proxy/scripts/kinds/graph-items/outcome.ts";
import {
  checkJudge,
  type JudgeRequest,
  type JudgeRun,
  prepareJudgeHome,
  runJudge,
} from "../../skills/owner-proxy/scripts/lib/graph-judge.ts";
import {
  answerOf,
  isolationFault,
} from "../../skills/owner-proxy/scripts/lib/graph-judge-output.ts";

export type Exclusion = "contaminated" | "toolsUnknown" | "unpriced" | "failed" | "refused";

export interface JudgeAnswer {
  verdict: Outcome | null;
  text: string;
  excluded: { as: Exclusion; why: string } | null;
  models: string[];
}

export function judgeAnswerOf(run: JudgeRun): JudgeAnswer {
  const verdict = answerOf(run.text)?.verdict;
  const fault = isolationFault(run);
  const showedTools = run.tools.length > 0 || (run.declared ?? []).length > 0 || run.advisor > 0;
  let excluded: JudgeAnswer["excluded"] = null;
  if (fault !== null && showedTools) excluded = { as: "contaminated", why: fault };
  else if (run.failure !== null) excluded = { as: "failed", why: run.failure };
  else if (fault !== null) {
    excluded = { as: run.declared === null ? "toolsUnknown" : "unpriced", why: fault };
  }
  return {
    verdict: OUTCOMES.find((outcome) => outcome === verdict) ?? null,
    text: run.text,
    excluded,
    models: run.models,
  };
}

export function refusalOf(
  answer: JudgeAnswer,
  item: string,
  recordsProject: string
): string | null {
  const read = readJudgeAnswer(answer.text, item, recordsProject);
  return read.kind === "refused" ? read.reason : null;
}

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

function failedAnswer(why: string): JudgeAnswer {
  return { verdict: null, text: "", excluded: { as: "failed", why }, models: [] };
}

async function askPacketJudge(request: JudgeRequest, prompt: string): Promise<JudgeAnswer> {
  const settings = await checkJudge(request);
  if (settings !== null) return failedAnswer(`the judge is not isolated: ${settings}`);
  return judgeAnswerOf(await runJudge(request, prompt, GRAPH_JUDGE_LIMIT_MS));
}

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
