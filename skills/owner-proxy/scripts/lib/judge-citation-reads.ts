import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { asObject, field, stringField } from "./json.ts";
import { resolveInstructionDecisions } from "./judge-instruction-decisions.ts";
import {
  requireDispatchReadAnswer,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import { evidenceList } from "./judge-reader-tools.ts";
import type { Evidence } from "./judge-stages.ts";
import type { JudgeWork } from "./judge-work.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export async function setDecisionReadTime(directory: string, replayCut?: string): Promise<void> {
  const path = join(directory, "decision-request.json");
  const request = asObject(await Bun.file(path).json());
  if (!request) throw new Error("The decision support request is unreadable");
  await writeFile(
    path,
    JSON.stringify({ ...request, as_of: replayCut ?? new Date().toISOString() }),
    {
      mode: 0o600,
    }
  );
}

export function latestDecisionRead(reads: string) {
  const entry = reads
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as unknown)
    .findLast((line) => field(line, "name") === "dispatch_decision_support");
  const value = field(entry, "value");
  if (!value) return;
  const records = field(value, "records");
  return {
    session: stringField(value, "session"),
    asOf: stringField(value, "as_of"),
    records: records === undefined ? [] : evidenceList(records),
  };
}

export function instructionDecisionRead(config: ProxyConfig, work: JudgeWork, asOf?: string) {
  return {
    ownerEmail: config.owner.email,
    asOf,
    async readDispatch(path: string, cut?: string) {
      const target = cut
        ? `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}`
        : path;
      return withJudgeRead(
        config,
        work,
        path,
        async () => {
          const result = await captureCommand(["dispatch", "api", "--path", target], {
            timeoutMs: 30_000,
          });
          return requireDispatchReadAnswer(
            path,
            dispatchApiAnswer(result.code, result.stdout, result.stderr)
          );
        },
        () => new Date(),
        (error) => !(error instanceof WakeDeadlineExceeded)
      );
    },
  };
}

export async function resolveVerdictCitations(
  evidence: readonly Evidence[],
  receipt: ReturnType<typeof latestDecisionRead>,
  config: ProxyConfig,
  work: JudgeWork
) {
  if (
    !receipt?.records.some(
      ({ kind, link }) => kind !== "principle" && evidence.some((point) => point.link === link)
    )
  )
    return [];
  if (!receipt.asOf) throw new UnreadableJudgeFact("The cited decision has no reader cutoff");
  return resolveInstructionDecisions(
    evidence,
    receipt.records,
    instructionDecisionRead(config, work, receipt.asOf)
  );
}
