import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { InstructionSeal } from "./instruction-seal.ts";
import type { JudgeQualifier } from "./judge-files.ts";
import type { JudgeFacts } from "./judge-packet.ts";
import type { JudgeVerdict, UnreadableVerdict } from "./judge-stages.ts";
import type { JudgeJob } from "./judge-work.ts";

export type JudgeKind = JudgeJob["work"]["kind"];
export type FirstJudgeContext = Readonly<{
  job: JudgeJob;
  config: ProxyConfig;
  facts: JudgeFacts;
}>;
export type RevisionJudgeContext = FirstJudgeContext &
  Readonly<{
    before: JudgeVerdict;
    argument: string;
    link: string;
    replaying: boolean;
    firstPrompt: string;
    optionLabels?: readonly string[];
    multiple: boolean;
  }>;
export type ReplayJudgeContext = Readonly<{
  job: JudgeJob;
  config: ProxyConfig;
  saved: ProxyEntry;
}>;
export type FinalAppendJudgeContext = Readonly<{
  job: JudgeJob;
  entry: ProxyEntry;
  seal: InstructionSeal;
  config: ProxyConfig;
  records: readonly ProxyEntry[];
  canDecide: () => Promise<boolean>;
}>;
export type { UnreadableVerdict };
export type FinalAppendRefusal = { cancel: true; reason: string };

export interface JudgeKindPolicy {
  judgeCommand?: (work: unknown, config: ProxyConfig) => Promise<{ session: string; pid: number }>;
  firstPrompt?: (context: FirstJudgeContext) => string;
  decodeFirst?: (output: unknown, context: FirstJudgeContext) => JudgeVerdict;
  revisionPrompt?: (context: RevisionJudgeContext) => string;
  decodeRevision?: (output: unknown, context: RevisionJudgeContext) => JudgeVerdict;
  unreadableFirstVerdict?: (
    fallback: UnreadableVerdict,
    context: FirstJudgeContext
  ) => JudgeVerdict;
  unreadableLateVerdict?: (
    fallback: UnreadableVerdict,
    before: JudgeVerdict,
    context: FirstJudgeContext
  ) => JudgeVerdict;
  skipEmptyLateArgument?: boolean;
  refreshReplayGuidance?: (context: ReplayJudgeContext) => boolean;
  validateFinalAppend?: (
    context: FinalAppendJudgeContext
  ) => FinalAppendRefusal | undefined | Promise<FinalAppendRefusal | undefined>;
  qualify?: JudgeQualifier;
}

const policies = new Map<string, Readonly<JudgeKindPolicy>>();

export function registerJudgeKindPolicy(kind: JudgeKind, policy: JudgeKindPolicy): void {
  const registered = policies.get(kind);
  const hooks = { ...policy };
  for (const name of Object.keys(hooks) as (keyof JudgeKindPolicy)[]) {
    if (hooks[name] === undefined) delete hooks[name];
    else if (registered?.[name] !== undefined)
      throw new Error(`Judge policy hook ${name} is already registered for ${kind}`);
  }
  policies.set(kind, { ...registered, ...hooks });
}

export function judgeKindPolicy(kind: string): Readonly<JudgeKindPolicy> {
  return policies.get(kind) ?? {};
}
