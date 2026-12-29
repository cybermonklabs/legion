import type { GraphEntry } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import type { JudgeRun } from "../../../../skills/owner-proxy/scripts/lib/graph-judge.ts";
import type { JudgingDeps } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/judging.ts";
import { type CtxStub, graphCtx, judgeRun, NOW, packetDeps } from "./graph-kind.ts";

export type Answer = (dir: string, prompt: string) => Partial<JudgeRun>;

export interface Judging {
  deps: JudgingDeps;
  calls: string[];
  prompts: string[];
  recorded: GraphEntry[];
}

export function judging(
  state: string,
  answers: Record<string, Answer[]>,
  ctx: CtxStub = {}
): Judging {
  const calls: string[] = [];
  const prompts: string[] = [];
  const recorded: GraphEntry[] = [];
  let n = 0;
  const deps: JudgingDeps = {
    state,
    packet: packetDeps(graphCtx(ctx, calls), calls),
    search: async (query, project) => {
      calls.push(`dispatch search ${query}${project === null ? "" : ` in ${project}`}`);
      return { ok: true, text: `1 result for "${query}"\nACME-3 [todo] Renew the contract` };
    },
    judge: async ({ dir, prompt }) => {
      prompts.push(prompt);
      const item = JSON.parse(await Bun.file(`${dir}/work-item.json`).text()).item as string;
      calls.push(`judge ${item}`);
      const answer = answers[item]?.shift();
      const run = judgeRun({ session: `judge-${++n}` });
      return answer === undefined
        ? { ...run, text: "no answer" }
        : { ...run, ...answer(dir, prompt) };
    },
    record: async (entry) => {
      recorded.push(entry);
    },
    reference: "REFERENCE-MARKER\n",
    session: "parent-session",
    acts: new Map(),
    now: () => NOW,
  };
  return { deps, calls, prompts, recorded };
}
