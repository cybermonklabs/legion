import { createHash } from "node:crypto";

export interface Evidence {
  link: string;
  quote: string;
}

export type JudgeVerdict = { evidence: Evidence[] } & (
  | { verdict: "act"; act_text: string; action?: string; selected?: string[] }
  | { verdict: "hold"; hold_reason: string }
  | { verdict: "cannot_judge"; cannot_judge_reason: string }
);

export function hashVerdict(verdict: JudgeVerdict): string {
  return createHash("sha256").update(JSON.stringify(verdict)).digest("hex");
}

export interface FixedVerdict {
  verdict: JudgeVerdict;
  hash: string;
  at: string;
}

interface Stages {
  initial: () => Promise<JudgeVerdict>;
  persistBefore: (verdict: JudgeVerdict, hash: string, at: string) => Promise<void>;
  readArgument: () => Promise<string>;
  final: (
    argument: string,
    before: JudgeVerdict
  ) => Promise<{ verdict: JudgeVerdict; new_fact?: string }>;
  initialReads?: () => string;
  now?: () => Date;
  resume?: FixedVerdict;
}

export async function judgeInStages(stages: Stages) {
  const before = stages.resume?.verdict ?? (await stages.initial());
  const firstReads = `${stages.initialReads?.() ?? ""}\n${JSON.stringify(before)}`;
  const at = stages.resume?.at ?? (stages.now?.() ?? new Date()).toISOString();
  const hash = hashVerdict(before);
  if (stages.resume) {
    if (hash !== stages.resume.hash)
      throw new Error("The first verdict does not match its recorded hash");
  } else {
    await stages.persistBefore(before, hash, at);
  }

  const argument = await stages.readArgument();
  const revised = argument.trim() === "" ? null : await stages.final(argument, before);
  const fact = revised?.new_fact?.trim();
  const changed =
    revised &&
    before.verdict !== "hold" &&
    fact &&
    argument.includes(fact) &&
    !firstReads.includes(fact) &&
    !firstReads.includes(JSON.stringify(fact).slice(1, -1));
  return {
    verdict_before: before,
    verdict_before_at: at,
    verdict_before_hash: hash,
    verdict: changed ? revised.verdict : before,
    ...(changed ? { new_fact: fact } : {}),
  };
}
