import { existsSync } from "node:fs";
import { rename, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { asObject, field, stringField } from "./json.ts";
import { gitObject } from "./judge-architecture-source.ts";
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

function hasCheckout(path: string): boolean {
  for (let directory = resolve(path); ; directory = dirname(directory)) {
    if (
      existsSync(join(directory, ".git")) ||
      (existsSync(join(directory, "HEAD")) && existsSync(join(directory, "objects")))
    )
      return true;
    if (dirname(directory) === directory) return false;
  }
}

async function mainAt(checkout: string, cutoff: string): Promise<string | null> {
  if (!hasCheckout(checkout)) return null;
  for (const ref of ["refs/remotes/origin/main", "refs/heads/main"]) {
    const result = await captureCommand(
      [
        "git",
        "-C",
        checkout,
        "log",
        "-1",
        "--first-parent",
        "--no-show-signature",
        "--format=%H",
        `--before=${cutoff}`,
        ref,
        "--",
      ],
      {
        timeoutMs: 10_000,
        env: { ...process.env, GIT_NO_LAZY_FETCH: "1", GIT_NO_REPLACE_OBJECTS: "1" },
      }
    );
    if (result.code === 0) {
      const revision = result.stdout.trim();
      return gitObject.test(revision) ? revision : null;
    }
  }
  return null;
}

export async function sealDecisionMainRevision(
  directory: string,
  checkout: string,
  cutoff: string,
  newJudgement: boolean
): Promise<string | null> {
  const path = join(directory, "decision-main-revision.json");
  const packet = Bun.file(path);
  if (await packet.exists()) {
    const revision: unknown = await packet.json();
    if (revision === null || (typeof revision === "string" && gitObject.test(revision)))
      return revision;
    throw new Error("The sealed decision architecture revision is unreadable");
  }
  const revision = newJudgement ? await mainAt(checkout, cutoff) : null;
  const pending = `${path}.pending`;
  await writeFile(pending, JSON.stringify(revision), { mode: 0o600 });
  await rename(pending, path);
  return revision;
}

export async function setDecisionReadTime(
  directory: string,
  replayCut?: string,
  mainRevision?: string | null
): Promise<void> {
  const path = join(directory, "decision-request.json");
  const request = asObject(await Bun.file(path).json());
  if (!request) throw new Error("The decision support request is unreadable");
  await writeFile(
    path,
    JSON.stringify({
      ...request,
      as_of: replayCut ?? new Date().toISOString(),
      main_revision: mainRevision,
    }),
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
